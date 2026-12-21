package companion

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const companionBundleID = "ai.webuddy.companion"

// BuildInfoPlist builds a valid macOS Info.plist declaring the webuddy:// URL scheme.
func BuildInfoPlist(bundleID, appName string) string {
	if bundleID == "" {
		bundleID = companionBundleID
	}
	if appName == "" {
		appName = "Webuddy Companion"
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleExecutable</key>
	<string>applet</string>
	<key>CFBundleIdentifier</key>
	<string>%s</string>
	<key>CFBundleName</key>
	<string>%s</string>
	<key>CFBundlePackageType</key>
	<string>APPL</string>
	<key>CFBundleShortVersionString</key>
	<string>1.0.0</string>
	<key>LSUIElement</key>
	<false/>
	<key>CFBundleURLTypes</key>
	<array>
		<dict>
			<key>CFBundleURLName</key>
			<string>Webuddy Companion Protocol</string>
			<key>CFBundleURLSchemes</key>
			<array>
				<string>webuddy</string>
			</array>
		</dict>
	</array>
</dict>
</plist>
`, xmlEscape(bundleID), xmlEscape(appName))
}

// InstallProtocolHandler registers webuddy:// URL handling on macOS or Linux.
func InstallProtocolHandler(binaryPath, targetAppDir string) (string, error) {
	if strings.TrimSpace(binaryPath) == "" {
		exe, err := os.Executable()
		if err != nil {
			return "", fmt.Errorf("locate companion executable: %w", err)
		}
		binaryPath = exe
	}
	absBin, err := filepath.Abs(expandHome(binaryPath))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(absBin); err != nil {
		return "", fmt.Errorf("companion binary not found at %s: %w", absBin, err)
	}

	switch runtime.GOOS {
	case "darwin":
		return installMacOSProtocol(absBin, targetAppDir)
	case "linux":
		return installLinuxProtocol(absBin)
	case "windows":
		return installWindowsProtocol(absBin)
	default:
		return "", fmt.Errorf("protocol installer not supported on %s", runtime.GOOS)
	}
}

// IsProtocolInstalled checks if the macOS or Linux webuddy:// handler artifact is present.
func IsProtocolInstalled() (bool, string) {
	if runtime.GOOS == "darwin" {
		for _, dir := range []string{expandHome("~/Applications"), "/Applications"} {
			appPath := filepath.Join(dir, "Webuddy Companion.app")
			plist := filepath.Join(appPath, "Contents", "Info.plist")
			if raw, err := os.ReadFile(plist); err == nil && strings.Contains(string(raw), "webuddy") {
				return true, appPath
			}
		}
		return false, ""
	}
	if runtime.GOOS == "linux" {
		desktop := expandHome("~/.local/share/applications/webuddy-companion.desktop")
		if _, err := os.Stat(desktop); err == nil {
			return true, desktop
		}
	}
	if runtime.GOOS == "windows" {
		return isWindowsProtocolInstalled()
	}
	return false, ""
}

func installMacOSProtocol(absBin, targetAppDir string) (string, error) {
	if strings.TrimSpace(targetAppDir) == "" {
		targetAppDir = expandHome("~/Applications")
	} else {
		targetAppDir = expandHome(targetAppDir)
	}
	if err := os.MkdirAll(targetAppDir, 0o755); err != nil {
		return "", err
	}
	appPath := filepath.Join(targetAppDir, "Webuddy Companion.app")
	_ = os.RemoveAll(appPath)

	script := fmt.Sprintf(`on open location this_URL
	do shell script "%s open-url " & quoted form of this_URL & " >/dev/null 2>&1 &"
end open location

on run
	do shell script "%s app >/dev/null 2>&1 &"
end run
`, strings.ReplaceAll(shellQuote(absBin), `"`, `\"`), strings.ReplaceAll(shellQuote(absBin), `"`, `\"`))

	tmpScript, err := os.CreateTemp("", "webuddy-companion-*.applescript")
	if err != nil {
		return "", err
	}
	tmpPath := tmpScript.Name()
	defer os.Remove(tmpPath)
	if _, err := tmpScript.WriteString(script); err != nil {
		_ = tmpScript.Close()
		return "", err
	}
	_ = tmpScript.Close()

	if out, err := exec.Command("/usr/bin/osacompile", "-o", appPath, tmpPath).CombinedOutput(); err != nil {
		return "", fmt.Errorf("osacompile failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}

	plistPath := filepath.Join(appPath, "Contents", "Info.plist")
	if err := os.WriteFile(plistPath, []byte(BuildInfoPlist(companionBundleID, "Webuddy Companion")), 0o644); err != nil {
		return "", fmt.Errorf("write Info.plist: %w", err)
	}

	lsregister := "/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"
	if _, err := os.Stat(lsregister); err == nil {
		if out, err := exec.Command(lsregister, "-f", appPath).CombinedOutput(); err != nil {
			return appPath, fmt.Errorf("registered app with warning (lsregister failed: %v %s)", err, strings.TrimSpace(string(out)))
		}
	}
	return appPath, nil
}

func installLinuxProtocol(absBin string) (string, error) {
	dir := expandHome("~/.local/share/applications")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	desktopPath := filepath.Join(dir, "webuddy-companion.desktop")
	content := fmt.Sprintf(`[Desktop Entry]
Type=Application
Name=Webuddy Companion
Exec=%s open-url %%u
Terminal=false
MimeType=x-scheme-handler/webuddy;
NoDisplay=true
`, absBin)
	if err := os.WriteFile(desktopPath, []byte(content), 0o644); err != nil {
		return "", err
	}
	if xdg := findBinary("xdg-mime"); xdg != "" {
		_ = exec.Command(xdg, "default", "webuddy-companion.desktop", "x-scheme-handler/webuddy").Run()
	}
	return desktopPath, nil
}

const windowsProtocolRegKey = `HKCU\Software\Classes\webuddy`

// buildWindowsProtocolRegArgs returns the reg.exe argument lists required to
// register webuddy:// under HKCU without requiring UAC admin privileges.
func buildWindowsProtocolRegArgs(absBin string) [][]string {
	quoted := fmt.Sprintf(`"%s" open-url "%%1"`, strings.ReplaceAll(strings.TrimSpace(absBin), `"`, `\"`))
	return [][]string{
		{"add", windowsProtocolRegKey, "/ve", "/t", "REG_SZ", "/d", "URL:Webuddy Companion Protocol", "/f"},
		{"add", windowsProtocolRegKey, "/v", "URL Protocol", "/t", "REG_SZ", "/d", "", "/f"},
		{"add", windowsProtocolRegKey + `\DefaultIcon`, "/ve", "/t", "REG_SZ", "/d", fmt.Sprintf(`"%s",0`, absBin), "/f"},
		{"add", windowsProtocolRegKey + `\shell\open\command`, "/ve", "/t", "REG_SZ", "/d", quoted, "/f"},
	}
}

func installWindowsProtocol(absBin string) (string, error) {
	regExe := findBinary("reg")
	if regExe == "" {
		regExe = "reg.exe"
	}
	for _, args := range buildWindowsProtocolRegArgs(absBin) {
		cmd := exec.Command(regExe, args...)
		detachProcess(cmd)
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("register webuddy:// protocol failed (%v): %s", err, strings.TrimSpace(string(out)))
		}
	}
	return windowsProtocolRegKey, nil
}

func isWindowsProtocolInstalled() (bool, string) {
	regExe := findBinary("reg")
	if regExe == "" {
		regExe = "reg.exe"
	}
	cmd := exec.Command(regExe, "query", windowsProtocolRegKey+`\shell\open\command`, "/ve")
	detachProcess(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return false, ""
	}
	if strings.Contains(strings.ToLower(string(out)), "open-url") {
		return true, windowsProtocolRegKey
	}
	return false, ""
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	return r.Replace(s)
}
