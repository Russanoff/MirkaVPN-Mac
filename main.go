// МиркаВПН для macOS.
//
// Устройство: одна программа в двух ролях.
//
//	mirka ui <папка Resources>  - запускается значком приложения: при первом запуске (или после обновления)
//	                              с паролем администратора ставит службу, затем открывает окно управления.
//	mirka daemon                 - служба (root, launchd): держит ядро sing-box с туннелем, DNS, режим «Авто»,
//	                              и отдаёт окно управления на http://127.0.0.1:<порт из ui.port> (только с этого
//	                              компьютера, запросы - только с ключом из файла ui.key). Порты не фиксированы:
//	                              на Mac их может занимать другая программа (например, VS Code).
package main

import (
	"fmt"
	"os"
)

const (
	Version   = "1.0.1"
	BaseURL   = "https://subs.mirkaprotected.ru"
	BotURL    = "https://t.me/mirkaprotecbot"
	Label     = "ru.mirkaprotected.vpn"
	PlistPath = "/Library/LaunchDaemons/ru.mirkaprotected.vpn.plist"
	UIPortMin = 47190 // окно управления: первый свободный из 47190…47289, номер - в файле ui.port
	TunDNS    = "172.19.0.2"
)

// Dir - папка службы. MIRKA_DEV_DIR - только для проверки на компьютере разработчика (без root и без туннеля).
var Dir = "/Library/Application Support/MirkaVPN"
var devMode = os.Getenv("MIRKA_DEV_DIR") != ""

func main() {
	if devMode {
		Dir = os.Getenv("MIRKA_DEV_DIR")
	}
	cmd := "ui"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "daemon":
		runDaemon()
	case "ui":
		res := ""
		if len(os.Args) > 2 {
			res = os.Args[2]
		}
		runUI(res)
	case "version":
		fmt.Println(Version)
	default:
		fmt.Fprintln(os.Stderr, "usage: mirka [ui <resources>|daemon|version]")
		os.Exit(2)
	}
}
