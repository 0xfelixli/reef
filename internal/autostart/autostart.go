package autostart

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

const label = "com.0xfelixli.reef"

func plistPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", label+".plist")
}

func IsEnabled() bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	_, err := os.Stat(plistPath())
	return err == nil
}

func Enable(binPath string) error {
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("autostart is currently only supported on macOS")
	}
	if binPath == "" {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		binPath = exe
	}
	p := plistPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
		<string>serve</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
</dict>
</plist>
`, label, binPath)
	if err := os.WriteFile(p, []byte(plist), 0o644); err != nil {
		return err
	}
	_ = exec.Command("launchctl", "unload", p).Run()
	return exec.Command("launchctl", "load", p).Run()
}

func Disable() error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	p := plistPath()
	_ = exec.Command("launchctl", "unload", p).Run()
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
