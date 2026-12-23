#!/usr/bin/env bash
# Создаёт или обновляет файл паролей Mosquitto (data/mosquitto/passwd)
# из MQTT_USERNAME и MQTT_PASSWORD в .env. Пароль не выводится в лог.
set -euo pipefail
umask 077

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ENV_FILE="${ROOT_DIR}/.env"
PASSWD_DIR="${ROOT_DIR}/data/mosquitto"
PASSWD_FILE="${PASSWD_DIR}/passwd"
IMAGE="${MOSQUITTO_IMAGE:-eclipse-mosquitto:2}"

if [[ ! -f "$ENV_FILE" ]]; then
  echo "Ошибка: не найден ${ENV_FILE}. Скопируйте .env.example в .env и заполните значения." >&2
  exit 1
fi

# Читаем последнее непустое значение переменной из .env, снимая кавычки.
read_env() {
  local key="$1"
  local line
  line="$(grep -E "^[[:space:]]*${key}=" "$ENV_FILE" | tail -n 1 || true)"
  line="${line#*=}"
  line="${line%$'\r'}"
  line="${line#"${line%%[![:space:]]*}"}"
  line="${line%"${line##*[![:space:]]}"}"
  if [[ "$line" =~ ^\"(.*)\"$ ]]; then
    line="${BASH_REMATCH[1]}"
  elif [[ "$line" =~ ^\'(.*)\'$ ]]; then
    line="${BASH_REMATCH[1]}"
  fi
  printf '%s' "$line"
}

USERNAME="${MQTT_USERNAME:-$(read_env MQTT_USERNAME)}"
PASSWORD="${MQTT_PASSWORD:-$(read_env MQTT_PASSWORD)}"

if [[ -z "$USERNAME" ]]; then
  echo "Ошибка: MQTT_USERNAME не задан в .env" >&2
  exit 1
fi
if [[ -z "$PASSWORD" ]]; then
  echo "Ошибка: MQTT_PASSWORD не задан в .env (пустой пароль недопустим)" >&2
  exit 1
fi

mkdir -p "$PASSWD_DIR"

# Пароль передаётся через окружение контейнера, а не через аргументы командной
# строки хоста, и не печатается. Контейнер запускается от root только внутри
# этого одноразового запуска, чтобы выставить владельца passwd-файла и каталога
# UID/GID 1883 (пользователь mosquitto в образе eclipse-mosquitto:2) и права
# 0600/0750: файл не должен быть доступен другим пользователям хоста.
docker run --rm --user 0:0 \
  -e MQTT_USERNAME="$USERNAME" \
  -e MQTT_PASSWORD="$PASSWORD" \
  -v "${PASSWD_DIR}:/mosquitto/data" \
  --entrypoint sh "$IMAGE" -c \
  'umask 077 && chown 1883:1883 /mosquitto/data && chmod 750 /mosquitto/data && mosquitto_passwd -b -c /mosquitto/data/passwd "$MQTT_USERNAME" "$MQTT_PASSWORD" && chown 1883:1883 /mosquitto/data/passwd && chmod 600 /mosquitto/data/passwd'

echo "Файл паролей Mosquitto обновлён: ${PASSWD_FILE} (пользователь: ${USERNAME}, права: 0600, владелец 1883:1883)"
