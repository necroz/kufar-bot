#!/usr/bin/env bash
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

# 1. В отслеживаемых файлах не должно быть .env и data/.
if git ls-files | grep -qE '(^|/)\.env$|(^|/)data/'; then
  echo "security-check: в репозитории найдены .env или data/:" >&2
  git ls-files | grep -E '(^|/)\.env$|(^|/)data/' >&2
  exit 1
fi

# 2. Поиск настоящих секретов: токен Telegram, литеральный пароль MQTT,
#    числовой список администраторов. Пример окружения и README исключены как
#    шаблоны; документация проверяется наравне с кодом. Сам скрипт исключён,
#    потому что содержит текст регулярного выражения.
secret_pattern="TELEGRAM_BOT_TOKEN=[0-9]+:|MQTT_PASSWORD=[\"']?[^\$\"'.[:space:]]|ADMIN_TELEGRAM_IDS=[\"']?[0-9]"
if git grep -nE "$secret_pattern" -- ':!*.example' ':!README.md' ':!scripts/security-check.sh'; then
  echo "security-check: найдены похожие на секреты значения" >&2
  exit 1
fi

# 3. Тесты, ветеринарная проверка, форматирование и сборка без CGO.
go test ./...
go vet ./...
if [[ -n "$(gofmt -l .)" ]]; then
  echo "security-check: gofmt требует форматирования:" >&2
  gofmt -l . >&2
  exit 1
fi
CGO_ENABLED=0 go build ./...
