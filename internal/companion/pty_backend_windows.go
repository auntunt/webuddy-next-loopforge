//go:build windows

package companion

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

type ptyHandle interface {
	Read(p []byte) (int, error)
	Write(p []byte) (int, error)
	Resize(cols, rows uint16) error
	Wait() (int, error)
	Kill() error
	Close() error
}

var (
	modKernel32ConPTY            = windows.NewLazySystemDLL("kernel32.dll")
	procCreatePseudoConsole      = modKernel32ConPTY.NewProc("CreatePseudoConsole")
	procResizePseudoConsole      = modKernel32ConPTY.NewProc("ResizePseudoConsole")
	procClosePseudoConsole       = modKernel32ConPTY.NewProc("ClosePseudoConsole")
	procInitializeProcThreadAttr = modKernel32ConPTY.NewProc("InitializeProcThreadAttributeList")
	procUpdateProcThreadAttr     = modKernel32ConPTY.NewProc("UpdateProcThreadAttribute")
	procDeleteProcThreadAttr     = modKernel32ConPTY.NewProc("DeleteProcThreadAttributeList")
)

const (
	procThreadAttributePseudoConsole = 0x00020016
	extendedStartupInfoPresent       = 0x00080000
	createUnicodeEnvironment         = 0x00000400
)

type startupInfoEx struct {
	StartupInfo   windows.StartupInfo
	AttributeList uintptr
}

type windowsConPTYHandle struct {
	mu      sync.Mutex
	hpc     windows.Handle
	inPipe  *os.File // write to child stdin
	outPipe *os.File // read from child stdout
	proc    windows.Handle
	thread  windows.Handle
	closed  bool
}

func startPTYCommand(bin string, args []string, dir string, env []string, cols, rows uint16) (ptyHandle, error) {
	if err := procCreatePseudoConsole.Find(); err != nil {
		return nil, fmt.Errorf("Windows ConPTY unavailable (requires Windows 10 1809+): %w", err)
	}
	resolvedBin := bin
	if p, err := exec.LookPath(bin); err == nil {
		resolvedBin = p
	}
	cmdLine := buildWindowsCommandLine(resolvedBin, args)
	// Batch/cmd shims (.cmd/.bat) must be invoked through cmd.exe /C under CreateProcessW.
	lowerBin := strings.ToLower(resolvedBin)
	if strings.HasSuffix(lowerBin, ".cmd") || strings.HasSuffix(lowerBin, ".bat") {
		comspec := os.Getenv("COMSPEC")
		if strings.TrimSpace(comspec) == "" {
			comspec = `C:\Windows\System32\cmd.exe`
		}
		cmdLine = buildWindowsCommandLine(comspec, append([]string{"/C", resolvedBin}, args...))
	}

	var ptyInRead, ptyInWrite windows.Handle
	if err := windows.CreatePipe(&ptyInRead, &ptyInWrite, nil, 0); err != nil {
		return nil, fmt.Errorf("create conpty input pipe: %w", err)
	}
	var ptyOutRead, ptyOutWrite windows.Handle
	if err := windows.CreatePipe(&ptyOutRead, &ptyOutWrite, nil, 0); err != nil {
		_ = windows.CloseHandle(ptyInRead)
		_ = windows.CloseHandle(ptyInWrite)
		return nil, fmt.Errorf("create conpty output pipe: %w", err)
	}

	coord := uintptr(uint32(cols) | (uint32(rows) << 16))
	var hpc windows.Handle
	r1, _, callErr := procCreatePseudoConsole.Call(
		coord,
		uintptr(ptyInRead),
		uintptr(ptyOutWrite),
		0,
		uintptr(unsafe.Pointer(&hpc)),
	)
	// Close child-side pipe ends in parent after handing them to ConPTY.
	_ = windows.CloseHandle(ptyInRead)
	_ = windows.CloseHandle(ptyOutWrite)
	if r1 != 0 {
		_ = windows.CloseHandle(ptyInWrite)
		_ = windows.CloseHandle(ptyOutRead)
		return nil, fmt.Errorf("CreatePseudoConsole failed (hr=0x%x): %v", r1, callErr)
	}

	var attrListSize uintptr
	_, _, _ = procInitializeProcThreadAttr.Call(0, 1, 0, uintptr(unsafe.Pointer(&attrListSize)))
	if attrListSize == 0 {
		attrListSize = 64
	}
	attrBuf := make([]byte, attrListSize)
	attrPtr := uintptr(unsafe.Pointer(&attrBuf[0]))
	if ok, _, err := procInitializeProcThreadAttr.Call(attrPtr, 1, 0, uintptr(unsafe.Pointer(&attrListSize))); ok == 0 {
		_, _, _ = procClosePseudoConsole.Call(uintptr(hpc))
		_ = windows.CloseHandle(ptyInWrite)
		_ = windows.CloseHandle(ptyOutRead)
		return nil, fmt.Errorf("InitializeProcThreadAttributeList: %w", err)
	}
	defer procDeleteProcThreadAttr.Call(attrPtr)

	if ok, _, err := procUpdateProcThreadAttr.Call(
		attrPtr,
		0,
		procThreadAttributePseudoConsole,
		uintptr(hpc),
		unsafe.Sizeof(hpc),
		0,
		0,
	); ok == 0 {
		_, _, _ = procClosePseudoConsole.Call(uintptr(hpc))
		_ = windows.CloseHandle(ptyInWrite)
		_ = windows.CloseHandle(ptyOutRead)
		return nil, fmt.Errorf("UpdateProcThreadAttribute: %w", err)
	}

	var siEx startupInfoEx
	siEx.StartupInfo.Cb = uint32(unsafe.Sizeof(siEx))
	siEx.AttributeList = attrPtr

	cmdLineUTF16, err := windows.UTF16PtrFromString(cmdLine)
	if err != nil {
		_, _, _ = procClosePseudoConsole.Call(uintptr(hpc))
		_ = windows.CloseHandle(ptyInWrite)
		_ = windows.CloseHandle(ptyOutRead)
		return nil, err
	}
	var dirUTF16 *uint16
	if strings.TrimSpace(dir) != "" {
		dirUTF16, err = windows.UTF16PtrFromString(dir)
		if err != nil {
			_, _, _ = procClosePseudoConsole.Call(uintptr(hpc))
			_ = windows.CloseHandle(ptyInWrite)
			_ = windows.CloseHandle(ptyOutRead)
			return nil, err
		}
	}

	var envBlock []uint16
	var envPtr *uint16
	flags := uint32(extendedStartupInfoPresent)
	if len(env) > 0 {
		envBlock = encodeWindowsEnvBlock(env)
		if len(envBlock) > 0 {
			envPtr = &envBlock[0]
			flags |= createUnicodeEnvironment
		}
	}

	var pi windows.ProcessInformation
	err = windows.CreateProcess(
		nil,
		cmdLineUTF16,
		nil,
		nil,
		false,
		flags,
		envPtr,
		dirUTF16,
		&siEx.StartupInfo,
		&pi,
	)
	if err != nil {
		_, _, _ = procClosePseudoConsole.Call(uintptr(hpc))
		_ = windows.CloseHandle(ptyInWrite)
		_ = windows.CloseHandle(ptyOutRead)
		return nil, fmt.Errorf("CreateProcess under ConPTY: %w", err)
	}

	return &windowsConPTYHandle{
		hpc:     hpc,
		inPipe:  os.NewFile(uintptr(ptyInWrite), "conpty-in"),
		outPipe: os.NewFile(uintptr(ptyOutRead), "conpty-out"),
		proc:    pi.Process,
		thread:  pi.Thread,
	}, nil
}

func buildWindowsCommandLine(bin string, args []string) string {
	parts := make([]string, 0, 1+len(args))
	parts = append(parts, syscall.EscapeArg(bin))
	for _, a := range args {
		parts = append(parts, syscall.EscapeArg(a))
	}
	return strings.Join(parts, " ")
}

func encodeWindowsEnvBlock(env []string) []uint16 {
	var out []uint16
	for _, kv := range env {
		if kv == "" {
			continue
		}
		out = append(out, utf16.Encode([]rune(kv))...)
		out = append(out, 0)
	}
	out = append(out, 0)
	return out
}

func (h *windowsConPTYHandle) Read(p []byte) (int, error) {
	return h.outPipe.Read(p)
}

func (h *windowsConPTYHandle) Write(p []byte) (int, error) {
	h.mu.Lock()
	in := h.inPipe
	closed := h.closed
	h.mu.Unlock()
	if closed || in == nil {
		return 0, errors.New("pty closed")
	}
	return in.Write(p)
}

func (h *windowsConPTYHandle) Resize(cols, rows uint16) error {
	h.mu.Lock()
	hpc := h.hpc
	closed := h.closed
	h.mu.Unlock()
	if closed || hpc == 0 || cols == 0 || rows == 0 {
		return nil
	}
	coord := uintptr(uint32(cols) | (uint32(rows) << 16))
	r1, _, callErr := procResizePseudoConsole.Call(uintptr(hpc), coord)
	if r1 != 0 {
		return fmt.Errorf("ResizePseudoConsole failed (hr=0x%x): %v", r1, callErr)
	}
	return nil
}

func (h *windowsConPTYHandle) Wait() (int, error) {
	_, err := windows.WaitForSingleObject(h.proc, windows.INFINITE)
	if err != nil {
		return 1, err
	}
	var exitCode uint32
	if err := windows.GetExitCodeProcess(h.proc, &exitCode); err != nil {
		return 1, err
	}
	return int(exitCode), nil
}

func (h *windowsConPTYHandle) Kill() error {
	h.mu.Lock()
	proc := h.proc
	h.mu.Unlock()
	if proc != 0 {
		return windows.TerminateProcess(proc, 1)
	}
	return nil
}

func (h *windowsConPTYHandle) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	hpc := h.hpc
	h.hpc = 0
	in := h.inPipe
	h.inPipe = nil
	out := h.outPipe
	h.outPipe = nil
	proc := h.proc
	h.proc = 0
	thread := h.thread
	h.thread = 0
	h.mu.Unlock()

	if hpc != 0 {
		_, _, _ = procClosePseudoConsole.Call(uintptr(hpc))
	}
	if in != nil {
		_ = in.Close()
	}
	if out != nil {
		_ = out.Close()
	}
	if thread != 0 {
		_ = windows.CloseHandle(thread)
	}
	if proc != 0 {
		_ = windows.CloseHandle(proc)
	}
	return nil
}
