package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// runUI: значок приложения. Ставит/обновляет службу при необходимости и открывает окно.
func runUI(res string) {
	if res == "" {
		exe, _ := os.Executable()
		res = filepath.Dir(exe)
	}
	if daemonVersion(uiPort()) != Version {
		if err := install(res); err != nil {
			alert("Не удалось установить службу МиркаВПН: " + err.Error())
			os.Exit(1)
		}
		ok := false
		for i := 0; i < 30 && !ok; i++ {
			time.Sleep(500 * time.Millisecond)
			ok = daemonVersion(uiPort()) == Version
		}
		if !ok {
			alert("Служба МиркаВПН не запустилась. Попробуйте открыть приложение ещё раз.")
			os.Exit(1)
		}
	}
	key, err := os.ReadFile(filepath.Join(Dir, "ui.key"))
	if err != nil {
		alert("Нет доступа к службе МиркаВПН: " + err.Error())
		os.Exit(1)
	}
	openWindow(fmt.Sprintf("http://127.0.0.1:%d/#k=%s", uiPort(), strings.TrimSpace(string(key))))
}

// uiPort: порт окна управления, который выбрала служба (0 - служба ещё не записала).
func uiPort() int {
	b, _ := os.ReadFile(filepath.Join(Dir, "ui.port"))
	p, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return p
}

func daemonVersion(port int) string {
	if port == 0 {
		return ""
	}
	c := http.Client{Timeout: 2 * time.Second}
	r, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/api/version", port))
	if err != nil {
		return ""
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(r.Body, 100))
	return strings.TrimSpace(string(b))
}

// install: install.sh из Resources с правами администратора (macOS спросит пароль).
func install(res string) error {
	script := filepath.Join(res, "install.sh")
	out, err := exec.Command("osascript",
		"-e", "on run argv",
		"-e", `do shell script "/bin/sh " & quoted form of (item 1 of argv) & " " & quoted form of (item 2 of argv) with prompt "МиркаВПН устанавливает службу VPN." with administrator privileges`,
		"-e", "end run", script, res).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if strings.Contains(msg, "-128") {
			return fmt.Errorf("установка отменена")
		}
		return fmt.Errorf("%v: %s", err, msg)
	}
	return nil
}

// openWindow: отдельное окно Chrome/Edge/Brave (как приложение), если они есть, иначе браузер по умолчанию.
func openWindow(url string) {
	for _, b := range []string{"Google Chrome", "Microsoft Edge", "Brave Browser", "Chromium"} {
		if _, err := os.Stat("/Applications/" + b + ".app"); err == nil {
			if exec.Command("open", "-na", b, "--args", "--app="+url, "--window-size=420,780").Run() == nil {
				return
			}
		}
	}
	_ = exec.Command("open", url).Run()
}

func alert(msg string) {
	_ = exec.Command("osascript", "-e", "on run argv", "-e",
		`display dialog (item 1 of argv) with title "МиркаВПН" buttons {"OK"} default button 1 with icon caution`,
		"-e", "end run", msg).Run()
}
