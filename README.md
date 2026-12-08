# МиркаВПН для macOS

Приложение «одна кнопка» для Mac (macOS 12+, Intel и Apple Silicon). Ядро — [sing-box](https://github.com/SagerNet/sing-box) 1.14.8.

Устройство:
- `MirkaVPN.app` при запуске ставит (один раз, с паролем администратора) службу launchd `ru.mirkaprotected.vpn`
  в `/Library/Application Support/MirkaVPN` и открывает окно управления (`http://127.0.0.1:19190`, только с ключом).
- Служба (root) запускает sing-box с туннелем, на время VPN направляет системный DNS в туннель, держит режим «Авто»:
  настоящая проверка интернета (100 КБ через VPN) и перебор узлов, если текущий не пропускает трафик.
- Окно управления: вход по коду из бота или ссылке подписки, выбор сервера, кнопка, срок подписки, журнал, удаление.

Сборка (можно на Linux): собрать sing-box для darwin/amd64 и darwin/arm64
(`CGO_ENABLED=0`, теги `with_gvisor,with_quic,with_utls,with_clash_api,badlinkname,tfogo_checklinkname0`,
`-ldflags "-checklinkname=0"`), затем `bash build.sh <папка с sing-box-darwin-*>`.

Лицензия GPL-3.0.
