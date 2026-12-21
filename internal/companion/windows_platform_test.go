package companion

import (
	"strings"
	"testing"
)

func TestBuildWindowsProtocolRegArgs(t *testing.T) {
	cmds := buildWindowsProtocolRegArgs(`C:\Users\dev\Webuddy\webuddy-companion.exe`)
	if len(cmds) != 4 {
		t.Fatalf("expected 4 reg.exe commands, got %d", len(cmds))
	}
	if cmds[0][1] != `HKCU\Software\Classes\webuddy` {
		t.Fatalf("unexpected root reg key: %v", cmds[0])
	}
	joined := strings.Join(cmds[3], " ")
	if !strings.Contains(joined, `webuddy-companion.exe" open-url "%1"`) {
		t.Fatalf("expected open-url %%1 handler in command: %s", joined)
	}
}

func TestBuildWindowsTerminalLaunch(t *testing.T) {
	exe, args := buildWindowsTerminalLaunch(
		`C:\Users\dev\AppData\Local\Microsoft\WindowsApps\wt.exe`,
		`C:\Program Files\PowerShell\7\pwsh.exe`,
		"codex",
		`C:\work\my repo`,
		`C:\Users\dev\AppData\Roaming\npm\codex.cmd`,
		[]string{"exec", "fix bug"},
		"fix bug",
	)
	if !strings.HasSuffix(exe, "wt.exe") {
		t.Fatalf("expected wt.exe, got %s", exe)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "-d C:\\work\\my repo") || !strings.Contains(joined, "Set-Location -LiteralPath 'C:\\work\\my repo'") || !strings.Contains(joined, "codex.cmd") {
		t.Fatalf("unexpected wt launch args: %s", joined)
	}

	// Fallback to PowerShell directly when wt.exe is unavailable.
	exe2, args2 := buildWindowsTerminalLaunch("", "", "shell", `C:\work\app`, "powershell.exe", nil, "")
	if exe2 != "powershell.exe" {
		t.Fatalf("expected powershell.exe fallback, got %s", exe2)
	}
	if len(args2) < 3 || args2[0] != "-NoExit" {
		t.Fatalf("unexpected powershell fallback args: %v", args2)
	}
}

func TestWindowsBinaryCandidates(t *testing.T) {
	cands := windowsBinaryCandidates("codex", `C:\Users\dev\AppData\Roaming`, `C:\Users\dev\AppData\Local`, `C:\Users\dev`, `C:\Program Files`)
	joined := strings.Join(cands, "\n")
	for _, want := range []string{"codex.cmd", "codex.exe", "npm", "WindowsApps", "scoop"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in windows candidates:\n%s", want, joined)
		}
	}
}

func TestResolveShellCommandWindowsAndUnix(t *testing.T) {
	bin, args := resolveShellCommand("windows", "cmd")
	if !strings.HasSuffix(strings.ToLower(bin), "cmd.exe") || len(args) != 0 {
		t.Fatalf("expected cmd.exe with no args, got bin=%q args=%v", bin, args)
	}
	bin2, _ := resolveShellCommand("windows", "shell")
	if strings.Contains(bin2, "/bin/zsh") || bin2 == "" {
		t.Fatalf("windows shell must never fall back to /bin/zsh, got %q", bin2)
	}
	bin3, args3 := resolveShellCommand("darwin", "shell")
	if bin3 == "" || len(args3) != 1 || args3[0] != "-l" {
		t.Fatalf("unexpected darwin shell: bin=%q args=%v", bin3, args3)
	}
}

func TestMergePathIntoEnvCaseInsensitive(t *testing.T) {
	env := []string{`SystemRoot=C:\Windows`, `Path=C:\Windows\System32`}
	got := mergePathIntoEnv(env, []string{`C:\Users\dev\tools`}, ";")
	pathCount := 0
	for _, kv := range got {
		if len(kv) >= 5 && strings.EqualFold(kv[:5], "PATH=") {
			pathCount++
			if kv != `Path=C:\Users\dev\tools;C:\Windows\System32` {
				t.Fatalf("unexpected merged Windows Path: %q", kv)
			}
		}
	}
	if pathCount != 1 {
		t.Fatalf("expected exactly 1 Path entry, got %d (%v)", pathCount, got)
	}
}
