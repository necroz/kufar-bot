# Kufar Bot

[![CI](https://github.com/necroz/kufar-bot/actions/workflows/ci.yml/badge.svg)](https://github.com/necroz/kufar-bot/actions/workflows/ci.yml)
[![Go](https://img.shields.io/github/go-mod/go-version/necroz/kufar-bot)](go.mod)
[![License](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Docker Compose](https://img.shields.io/badge/Docker%20Compose-ready-2496ED?logo=docker&logoColor=white)](docker-compose.yml)

**Telegram-бот для мониторинга объявлений на [Kufar.by](https://kufar.by).**
Настройте личные правила поиска — бот будет сам проверять новые объявления и
присылать подходящие лоты в Telegram. Дополнительно умеет публиковать события в
MQTT для Home Assistant.

Бот написан на Go, работает через long polling (публичный IP и вебхук не нужны),
хранит данные в SQLite и разворачивается вместе с брокером Mosquitto через
`docker compose`.

## Как это работает

```mermaid
flowchart LR
    U[Telegram] <-->|long polling| B[kufar-bot]
    B --> DB[(SQLite)]
    B -->|HTTPS| K[Kufar API]
    B -.->|MQTT| M[Mosquitto]
    M -.-> HA[Home Assistant]
```

## Возможности

- Личные правила поиска: поисковые фразы, include/exclude-слова,
  цена, регион/город, категория, состояние, продавец, фото, доставка, обмен,
  интервал проверки.
- Уведомления о новых объявлениях в Telegram: фото (или текст-fallback),
  цена в BYN, локация, описание и кнопка «Открыть на Kufar».
- Команды: `/start`, `/menu`, `/help`, `/add`, `/list`, `/show <id>`, `/history <id>`, `/status`,
  `/edit <id>`, `/cat <текст>`, `/cancel`, `/delete_me`, `/admin`.
- Кнопочное меню на `/start` и `/menu`: добавить поиск, мои поиски, инструкция,
  статус. В `/help` — пошаговая инструкция по заполнению критериев с примером
  «Keenetic + 1010, 1011, 1012, 1810».
- Фоновая проверка с разумной частотой: минимум раз в 30 минут, по умолчанию
  раз в 2 часа, варианты 30 минут / 1 час / 2 часа / 6 часов (максимум 6 часов).
- Импорт фильтров по ссылке Kufar (без скачивания страницы), справочник
  регионов и категорий.
- MQTT discovery для Home Assistant, состояние правил и события о новых лотах
  (только для правил владельца инстанса).
- Два режима доступа: закрытый (`ACCESS_MODE=closed`) и публичный
  (`ACCESS_MODE=open`) с квотами, антиспамом и блокировкой пользователей.

## История и состояние поиска

Откройте «Мои поиски» → «История уведомлений» или отправьте `/history 7`
для правила №7. Страница показывает до 10 доставленных лотов со ссылками,
ценами и временем проверки. Кнопка «Показать более ранние» открывает
следующую страницу без обращения к Kufar. Длинные дайджесты бот делит
на несколько сообщений и учитывает доставку каждой части отдельно.

При первом запуске новой версии бот автоматически добавляет в SQLite таблицу
`deliveries`. История начинается с новых уведомлений. Бот хранит название,
ссылку и цену вместе с идентификатором лота и правила. Ежедневная очистка
удаляет записи старше 90 дней. Сохранение изменений критериев, удаление
правила и `/delete_me` очищают соответствующую историю.

В `/status` видны план следующей проверки и число неудачных циклов подряд.
Ошибки нескольких фраз одного правила за цикл считаются одной неудачей.
По успешным фразам бот продолжает отправлять уведомления. После сбоя
к интервалу правила добавляется 1 минута, затем 2, 4, 8, 16 и максимум
30 минут. Успешная проверка возвращает обычный интервал.

## Безопасность

- Секреты (токен Telegram, пароли MQTT) хранятся только в `.env` или переменных
  окружения. `.env` и каталог `data/` исключены из git.
- Администраторы задаются исключительно переменной `ADMIN_TELEGRAM_IDS`.
  В Базе данных нет признака администратора, выдать админские права командой
  или кнопкой нельзя. Заблокировать администратора (в том числе себя) нельзя.
- Каждое правило принадлежит создавшему его пользователю. Пользователь видит,
  редактирует и удаляет только свои правила; админ не просматривает содержимое
  чужих правил — только статистику, список пользователей и блокировку.
- В логах нет Telegram-токена, паролей MQTT, текстов сообщений пользователей и
  содержимого чужих правил. SQL-запросы параметризованы.
- Mosquitto требует авторизацию (`allow_anonymous false`), пароль хранится
  только в виде хеша в `data/mosquitto/passwd` (не коммитится). Порт 1883 по
  умолчанию привязан к `127.0.0.1`; для Home Assistant укажите WireGuard-адрес
  VPS в `MQTT_BIND_IP`.
- В публичном режиме (`ACCESS_MODE=open`) любой пользователь Telegram может
  создать аккаунт и правила. Владелец инстанса должен следить за лимитами и
  блокировать злоупотребления через `/admin`.

## Требования

- Docker и Docker Compose v2 (для деплоя).
- Go 1.24+ (для локальной разработки и тестов).

## Быстрый старт (Docker Compose)

1. Создайте `.env` из примера и заполните значения:

   ```bash
   cp .env.example .env
   ```

   Обязательно укажите `TELEGRAM_BOT_TOKEN`, `ADMIN_TELEGRAM_IDS` и, если нужен
   MQTT, — `MQTT_OWNER_TELEGRAM_ID`, `MQTT_USERNAME` и `MQTT_PASSWORD`.

2. Подготовьте каталоги данных с правами для non-root пользователей
   контейнеров (бот — UID 10001, Mosquitto — UID 1883):

   ```bash
   mkdir -p data data/mosquitto
   sudo chown 10001:10001 data
   sudo chown 1883:1883 data/mosquitto
   ```

3. Создайте файл паролей Mosquitto (пароль берётся из `.env`, в лог не
   выводится). Скрипт создаёт `data/mosquitto/passwd` с правами `0600` и
   владельцем `1883:1883` (пользователь `mosquitto` в образе
   `eclipse-mosquitto:2`), а каталог — `0750`: файл не читается другими
   пользователями хоста, но доступен брокеру. Если используете другой образ с
   иным UID/GID, скорректируйте владельца файла и каталога.

   ```bash
   ./scripts/make-mosquitto-passwd.sh
   ```

4. Запустите сервисы:

   ```bash
   docker compose up -d --build
   docker compose logs -f bot
   ```

   Данные (SQLite и состояние Mosquitto) сохраняются в `./data`.

5. Остановка:

   ```bash
   docker compose down
   ```

## Настройка BotFather

1. Создайте бота у [@BotFather](https://t.me/BotFather) командой `/newbot` и
   получите токен.
2. При желании задайте описание и аватар (`/setdescription`, `/setuserpic`).
3. Команды можно прописать через `/setcommands`:

   ```text
   start - Начать работу
   menu - Главное меню
   help - Справка и инструкция
   add - Добавить правило
   list - Мои правила
   show - Показать правило и лоты
   history - История уведомлений
   status - Состояние бота
   edit - Изменить правило
   cat - Найти категорию Kufar
   cancel - Отменить действие
   delete_me - Удалить мои данные
   admin - Администрирование
   ```

4. Вставьте токен в `TELEGRAM_BOT_TOKEN` в `.env`. Группы не поддерживаются —
   только личные чаты.

## Переменные окружения (`.env`)

| Переменная | По умолчанию | Назначение |
|---|---|---|
| `TELEGRAM_BOT_TOKEN` | — (обязательно) | Токен бота от BotFather |
| `ADMIN_TELEGRAM_IDS` | — (обязательно) | ID администраторов через запятую |
| `ACCESS_MODE` | `closed` | `closed` или `open` |
| `TELEGRAM_ALLOWED_USER_IDS` | пусто | Белый список ID для `closed` |
| `MQTT_OWNER_TELEGRAM_ID` | пусто | Владелец MQTT-публикаций; пусто — MQTT выключен |
| `MQTT_URL` | `tcp://mosquitto:1883` | Адрес брокера |
| `MQTT_USERNAME` | `kufar-bot` | Логин MQTT |
| `MQTT_PASSWORD` | пусто | Пароль MQTT |
| `MQTT_BIND_IP` | `127.0.0.1` | IP для порта 1883 в compose |
| `MQTT_DISCOVERY_PREFIX` | `homeassistant` | Префикс discovery HA |
| `MQTT_TOPIC_PREFIX` | `kufar-bot` | Префикс топиков |
| `DATABASE_PATH` | `/data/kufar-bot.db` | Путь к SQLite |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `MAX_RULES_PER_USER` | `3` | Правил на пользователя |
| `DEFAULT_RULE_INTERVAL_SECONDS` | `7200` | Интервал проверки по умолчанию (2 часа) |
| `MIN_RULE_INTERVAL_SECONDS` | `1800` | Минимальный интервал (30 минут) |
| `MAX_QUERIES_PER_RULE` | `3` | Поисковых фраз в правиле |
| `MAX_KEYWORDS_PER_LIST` | `20` | Слов в include/exclude |
| `MAX_KEYWORD_LENGTH` | `50` | Длина слова |
| `MAX_QUERY_LENGTH` | `100` | Длина поисковой фразы |
| `MAX_NAME_LENGTH` | `64` | Длина имени правила |
| `MAX_PAGES_PER_QUERY` | `2` | Страниц Kufar на запрос |
| `KUFAR_MIN_REQUEST_INTERVAL` | `400ms` | Минимальная пауза между запросами к Kufar |
| `KUFAR_PROXY_URL` | пусто | Необязательный HTTP/SOCKS-прокси только для `api.kufar.by` (если VPS зарубежный и Kufar отвечает 403) |

## Локальная разработка

```bash
cp .env.example .env
# заполните TELEGRAM_BOT_TOKEN и ADMIN_TELEGRAM_IDS
go run ./cmd/kufar-bot
```

Для локального запуска без Mosquitto оставьте `MQTT_OWNER_TELEGRAM_ID` пустым —
Telegram-часть продолжит работать.

## Тесты и проверки

```bash
CGO_ENABLED=0 go build ./cmd/kufar-bot
go vet ./...
go test ./...
gofmt -l .
```

Проверка конфигурации Compose и отсутствия секретов:

```bash
cp .env.example .env
docker compose config >/dev/null
rm .env
git grep -nE 'BOT_TOKEN=.+|MQTT_PASSWORD=.+|PASSWORD=.+' -- ':!*.example' || true
```

## Блокировка Kufar по IP (403)

Kufar может отвечать `403 Доступ ограничен` на запросы с зарубежных IP. Если
VPS находится вне Беларуси, укажите в `.env` адрес HTTP/SOCKS-прокси с
белорусским выходом — он будет использоваться **только** для запросов к
`api.kufar.by`, остальной трафик (Telegram, MQTT) идёт напрямую:

```dotenv
KUFAR_PROXY_URL=http://10.77.0.2:18080
```

Прокси должен быть доступен с VPS, например по WireGuard, и желательно
ограничивать его только доменом `api.kufar.by:443`.

## Mosquitto и WireGuard

- Сервис `mosquitto` использует образ `eclipse-mosquitto:2`, конфиг
  `mosquitto/mosquitto.conf`, файл паролей `data/mosquitto/passwd` и хранит
  persistent-данные в `data/mosquitto/`.
- В конфиге включены `allow_anonymous false`, `password_file` и `persistence`.
- Порт публикуется как `${MQTT_BIND_IP:-127.0.0.1}:1883:1883`. Не открывайте 1883
  в интернет. Рекомендуемый вариант — WireGuard-адрес VPS (например,
  `MQTT_BIND_IP=10.8.0.1`), доступный только участникам вашей VPN-сети.
- Пароль MQTT генерируйте случайным (например, `openssl rand -base64 24`),
  записывайте в `MQTT_PASSWORD` в `.env` и пересоздавайте passwd-файл командой
  `./scripts/make-mosquitto-passwd.sh` после изменения пароля или логина.

## MQTT-интеграция Home Assistant

1. Убедитесь, что Home Assistant и VPS соединены через WireGuard и с HA
   доступен `MQTT_BIND_IP:1883`.
2. В Home Assistant откройте **Настройки → Устройства и службы → Добавить
   интеграцию → MQTT**.
3. Укажите:
   - брокер: WireGuard-адрес VPS (например, `10.8.0.1`);
   - порт: `1883`;
   - логин и пароль: значения `MQTT_USERNAME` и `MQTT_PASSWORD` из `.env`;
   - при желании включите discovery (он уже включён по умолчанию).
4. Задайте `MQTT_OWNER_TELEGRAM_ID` в `.env` и перезапустите бота. Сущности
   правил владельца появятся автоматически в устройстве «Kufar Bot»:
   `sensor` count, `sensor` min_price, `sensor` last_new_at и `binary_sensor`
   has_matches.

При паузе и возобновлении бот обновляет поле `enabled`. После переподключения
он повторяет discovery и сохранённые в памяти состояния, включая очистку
удалённых правил. События новых лотов повторно не отправляются. После
перезапуска процесса discovery восстанавливается из SQLite, а свежие данные
по активным правилам появятся при очередном успешном опросе.

Топики:

- `kufar-bot/status` — `online`/`offline` (retained, LWT);
- `kufar-bot/rules/<id>/state` — состояние правила (retained JSON);
- `kufar-bot/rules/<id>/new` — событие о новом лоте (JSON, не retained);
- `homeassistant/...` — discovery-конфиги.

MQTT необязателен: при недоступном брокере бот продолжает опрос Kufar и
уведомления в Telegram, а MQTT переподключается в фоне. События `…/new`
доставляются fire-and-forget и при недоступном брокере могут теряться;
надёжный канал уведомлений — Telegram.

### Пример автоматизации Home Assistant

```yaml
alias: Kufar Bot — новый лот
triggers:
  - trigger: mqtt
    topic: kufar-bot/rules/1/new
conditions: []
actions:
  - action: notify.mobile_app_phone
    data:
      title: "Kufar: {{ trigger.payload_json.title }}"
      message: >-
        {{ trigger.payload_json.price }} BYN —
        {{ trigger.payload_json.location }}
      data:
        url: "{{ trigger.payload_json.url }}"
mode: queued
```

Замените `1` на ID своего правила в Telegram (`/list`), а
`notify.mobile_app_phone` — на имя вашего сервиса уведомлений.

## Публичный бот

По умолчанию бот работает в закрытом режиме (`ACCESS_MODE=closed`): доступ
имеют только ID из `TELEGRAM_ALLOWED_USER_IDS` и администраторы из
`ADMIN_TELEGRAM_IDS`.

Чтобы сделать бота публичным, установите:

```dotenv
ACCESS_MODE=open
ADMIN_TELEGRAM_IDS=ваш_telegram_id
MQTT_OWNER_TELEGRAM_ID=ваш_telegram_id
```

Что важно знать:

- Любой пользователь Telegram может начать работу и создать правила. Учётные
  записи и правила изолированы по владельцу.
- Администраторы (`ADMIN_TELEGRAM_IDS`) всегда имеют доступ и команду `/admin`.
  Без хотя бы одного администратора бот не стартует; заблокировать
  администратора нельзя.
- Действуют квоты из `.env`: `MAX_RULES_PER_USER`, интервалы
  `MIN_RULE_INTERVAL_SECONDS`–21600 (30 минут – 6 часов), `MAX_QUERIES_PER_RULE`,
  `MAX_KEYWORDS_PER_LIST`, `MAX_KEYWORD_LENGTH`, `MAX_QUERY_LENGTH`,
  `MAX_NAME_LENGTH`, `MAX_PAGES_PER_QUERY`, а также антиспам команд
  (burst 5, 1 действие/сек на пользователя) и лимит 5 отдельных карточек за
  цикл (остальное — дайджестом).
- MQTT/Home Assistant получают только правила пользователя
  `MQTT_OWNER_TELEGRAM_ID`. Правила остальных пользователей в MQTT не
  публикуются. Если переменная пуста, MQTT отключён.
- `/delete_me` (с подтверждением) удаляет правила, историю `seen` и запись
  пользователя. Действие необратимо; история уведомлений в Telegram остаётся.
- Блокировка: `/admin block <telegram_id>` и `/admin unblock <telegram_id>`.
  Заблокированный пользователь не может пользоваться ботом; его правила не
  опрашиваются. В публичном режиме он получает сообщение «Доступ ограничен».

## Администрирование (`/admin`)

Доступно только ID из `ADMIN_TELEGRAM_IDS`:

- `/admin` — статистика: число пользователей, активных/заблокированных,
  правила в очереди, последние ошибки Kufar, состояние MQTT;
- `/admin users [offset]` — список пользователей (ID, username, число правил,
  статус блокировки);
- `/admin block <telegram_id>` — заблокировать пользователя;
- `/admin unblock <telegram_id>` — разблокировать пользователя.

Заблокировать администратора или самого себя нельзя. Обычным пользователям
команды `/admin` недоступны.

## Удаление своих данных (`/delete_me`)

Команда `/delete_me` запрашивает подтверждение кнопкой и после согласия удаляет
правила пользователя, записи `seen_ads`, историю `deliveries` и запись пользователя из SQLite.
Резервные копии `data/`, сделанные ранее, при этом не изменяются.

## Резервное копирование

Все постоянные данные находятся в каталоге `./data`:

- `data/kufar-bot.db` (SQLite, режим WAL; рядом могут быть `-wal` и `-shm`);
- `data/mosquitto/` (файл паролей и persistent-данные брокера).

Для корректной копии SQLite остановите бота или используйте `sqlite3 .backup`,
затем скопируйте каталог:

```bash
docker compose stop bot
cp -a data "backup-$(date +%F)"
docker compose start bot
```

Файл `.env` и `data/` не коммитятся в git. Храните резервные копии в
защищённом месте.

## Предупреждение о Kufar API

Бот использует **неофициальный публичный веб-API** `https://api.kufar.by` без
авторизации. API может измениться или ограничить доступ без предупреждения.
Не используйте бота для массового парсинга каталога, обхода капчи/антибота или
высокочастотного опроса. Бот соблюдает умеренный темп: не чаще одного запроса
к Kufar раз в `KUFAR_MIN_REQUEST_INTERVAL` (по умолчанию 400 мс), один
последовательный воркер, до 2 страниц на запрос, с ретраями и backoff.
Устанавливайте разумные интервалы правил и количество пользователей; вы
используете сервис на свой риск и отвечаете за соблюдение правил Kufar.

## Лицензия

[MIT](LICENSE).
