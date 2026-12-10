# go_api

Ett Go-API (endast standardbiblioteket) som styr Tuya-smartuttag lokalt i nätverket.
Körs i Docker, med HTTPS och API-nycklar.

## Struktur

```
cmd/api/              # servern, graceful shutdown
cmd/apikey/           # verktyg: skapa / lista / spärra API-nycklar
cmd/tuyasetup/        # hämtar uttag från Tuya-molnet + hittar dem i nätverket → .env
internal/tuya/        # lokalt Tuya-protokoll (3.3, 3.4, 3.5) + nätverkssökning
internal/tuyacloud/   # Tuya moln-API (bara för setup)
internal/plugs/       # uttag: på/av/växla/status/energi
internal/db/          # MySQL-anslutning + migreringar (internal/db/migrations/*.sql)
internal/store/       # alla SQL-frågor
internal/control/     # kör åtgärder på uttag och loggar dem som händelser
internal/jobs/        # bakgrund: scheman, timers, statusinsamling
internal/auth/        # API-nyckel-middleware + nyckelfil (bara hashar sparas)
internal/config/      # konfiguration via env-variabler
internal/server/      # routes + request-loggning
internal/handlers/    # HTTP-handlers
internal/color/       # färger i loggen
certs/                # TLS-certifikat (skapas av `make certs`, checkas inte in)
```

## Kom igång (Docker)

```sh
make certs                     # självsignerat certifikat för localhost (en gång)
make apikey NAME=min-klient    # skapar nyckel – kopiera den, den visas bara en gång
make up                        # bygger och startar på https://localhost:8081

curl --cacert certs/cert.pem -H "Authorization: Bearer sk_..." https://localhost:8081/hello
```

Efter kodändringar: `make up` (eller `docker compose up --build -d`). Stoppa: `make down`.

## Lokalt (utan Docker)

```sh
go run ./cmd/api  # https://localhost:3000 om certs/ finns, annars http
make run          # skapar certifikat vid behov och startar med https
```

## API-nycklar

Bara en SHA-256-hash av varje nyckel sparas (tabellen `api_clients`). Läcker databasen kan ingen använda nycklarna.

```sh
go run ./cmd/apikey create -name <namn>   # ny nyckel (visas en gång)
go run ./cmd/apikey list                  # lista
go run ./cmd/apikey revoke -id <id>       # spärra
```

Nya och spärrade nycklar gäller direkt – servern behöver inte startas om.

## Uttag (Tuya)

1. Lägg Tuya-projektets uppgifter i `.env`:
   ```
   TUYA_ACCESS_ID=...
   TUYA_ACCESS_SECRET=...
   TUYA_REGION=us        # Western America = us, Central Europe = eu
   ```
2. `make setup` (eller `go run ./cmd/tuyasetup`) – hämtar namn, id och local key från molnet,
   söker upp IP och protokollversion i nätverket och sparar uttagen i databasen.
   Hittas ett uttag inte: sätt IP:n med `PATCH /plugs/{id}` och kör igen, så provas versionen fram.
3. API:t läser in ändringar inom 30 sekunder. Molnet används inte när API:t kör – allt går lokalt.

Om ett uttag paras om i Smart Life-appen får det en ny local key – kör `make setup` igen.

```sh
curl -k -H "Authorization: Bearer sk_..." https://localhost:8081/plugs
curl -k -H "Authorization: Bearer sk_..." -X POST https://localhost:8081/plugs/1/toggle
```

## Databas (MySQL)

Anslutningen ställs in i `.env` (`DB_HOST`, `DB_PORT`, `DB_USER`, `DB_PASSWORD`, `DB_NAME`, `DB_TLS`,
`DB_TLS_CA`). Databasen och alla tabeller skapas automatiskt när API:t startar.

| Tabell        | Innehåll                                             |
|---------------|------------------------------------------------------|
| `plugs`       | uttagen (namn, device id, local key, ip, version)     |
| `api_clients` | API-nycklar (bara hash)                              |
| `plug_events` | händelselogg: varje på/av/växla, av vem och resultat |
| `plug_status` | statushistorik, sparas var `POLL_INTERVAL` (1m)      |
| `schedules`   | återkommande scheman                                 |
| `timers`      | engångstimers                                        |
| `plug_groups`, `plug_group_members` | grupper av uttag (t.ex. ett rum) |

Statushistorik äldre än `STATUS_RETENTION_DAYS` (90) rensas automatiskt.

Integrationstester mot en riktig MySQL:
```sh
docker run -d --rm --name mysql-test -e MYSQL_ROOT_PASSWORD=test -p 127.0.0.1:3399:3306 mysql:8.4
TEST_DB_HOST=127.0.0.1 TEST_DB_PORT=3399 TEST_DB_PASSWORD=test go test ./internal/store
docker stop mysql-test
```

## Routes

Alla utom `/healthz` kräver `Authorization: Bearer <api-nyckel>`. `{id}` är uttagets nummer eller namn.

| Metod  | Path                          | Beskrivning                                           |
|--------|-------------------------------|-------------------------------------------------------|
| GET    | `/healthz`                    | Health check (öppen)                                  |
| GET    | `/plugs`                      | Lista uttag                                           |
| GET    | `/plugs/{id}`                 | Status: på/av (+ watt/volt/mA om uttaget mäter)       |
| PATCH  | `/plugs/{id}`                 | Ändra `{"name","ip","version"}`                       |
| POST   | `/plugs/{id}/on` `/off` `/toggle` | Slå på / av / växla (loggas i historiken)         |
| GET    | `/plugs/{id}/history?limit=50`| Händelselogg                                          |
| GET    | `/plugs/{id}/status-history?hours=24` | Insamlad status                               |
| GET    | `/plugs/{id}/stats?days=7`    | Minuter på / online per dag                           |
| GET    | `/plugs/{id}/schedules`       | Lista scheman                                         |
| POST   | `/plugs/{id}/schedules`       | `{"action":"on","time":"07:00","days":["weekdays"]}` eller `{"action":"on","sun":"sunset","offset_minutes":-30}` |
| PATCH  | `/schedules/{sid}`            | `{"enabled":false}`                                   |
| DELETE | `/schedules/{sid}`            | Ta bort schema                                        |
| GET    | `/plugs/{id}/timers`          | Väntande timers                                       |
| POST   | `/plugs/{id}/timers`          | `{"action":"off","in_minutes":120}` eller `{"action":"off","at":"2026-12-11T07:00"}` |
| DELETE | `/timers/{tid}`               | Ta bort timer                                         |
| GET    | `/groups`                     | Lista grupper med uttag                               |
| POST   | `/groups`                     | `{"name":"Kontor","plugs":[1,"Taklampa"]}`            |
| GET    | `/groups/{gid}`               | Gruppen med läget för varje uttag                     |
| PATCH  | `/groups/{gid}`               | `{"name":"..."}` och/eller `{"plugs":[...]}` (ersätter) |
| DELETE | `/groups/{gid}`               | Ta bort gruppen (uttagen påverkas inte)               |
| POST   | `/groups/{gid}/on` `/off` `/toggle` | Styr alla uttag i gruppen samtidigt             |
| GET    | `/groups/{gid}/history`       | Händelser som gjorts via gruppen                      |
| GET    | `/groups/{gid}/schedules`     | Gruppens scheman                                      |
| POST   | `/groups/{gid}/schedules`     | `{"action":"off","time":"23:00","days":["alla"]}`     |
| GET    | `/groups/{gid}/timers`        | Gruppens väntande timers                              |
| POST   | `/groups/{gid}/timers`        | `{"action":"off","in_minutes":120}`                   |

`{gid}` är gruppens nummer eller namn. Toggle på en grupp släcker allt om något är tänt, annars tänds allt.
Scheman och timers för grupper ändras/tas bort via `/schedules/{sid}` och `/timers/{tid}`, precis som för uttag,
och följer gruppens aktuella uttag. Tas gruppen bort försvinner även dess scheman och timers.

Dagar i scheman: `mon`–`sun` (eller `mån`–`sön`), `weekdays`/`vardagar`, `weekend`/`helg`, eller tomt = alla dagar.

**Scheman efter solen:** `"sun": "sunrise"` / `"sunset"` (eller `"soluppgång"` / `"solnedgång"`) i stället för `"time"`,
med valfri `"offset_minutes"` (−180 till 180; −30 = 30 min före). Tiderna räknas ut lokalt från `LATITUDE`/`LONGITUDE`
i `.env` – ingen extern tjänst. Dagar utan soluppgång/solnedgång (midnattssol, polarnatt) hoppas över.
Alla scheman visar `next_run`.

## Konfiguration

| Variabel        | Default            | Beskrivning                                   |
|-----------------|--------------------|-----------------------------------------------|
| `PORT`          | `3000`             | compose använder `8081`, ändra med `API_PORT` |
| `TLS_CERT_FILE` | –                  | HTTPS aktiveras när båda TLS-variablerna finns |
| `TLS_KEY_FILE`  | –                  |                                               |
| `NO_COLOR` / `FORCE_COLOR` | –       | stäng av / tvinga färger i loggen             |
| `DB_*`          | –                  | MySQL, se ovan                                |
| `POLL_INTERVAL` | `1m`               | hur ofta status sparas (`0` = av)             |
| `STATUS_RETENTION_DAYS` | `90`       | hur länge statushistorik sparas               |
| `LATITUDE`, `LONGITUDE` | –          | din position (ort räcker), för solscheman     |
| `TUYA_ACCESS_ID/_SECRET/_REGION` | – | Tuya-projektet, bara för `make setup`      |

`.env` läses automatiskt (både lokalt och av docker compose). Den checkas inte in.

## HTTPS i produktion

`make certs` ger ett självsignerat certifikat – bara för utveckling. I produktion: använd ett riktigt
certifikat (t.ex. Let's Encrypt) via `TLS_CERT_FILE`/`TLS_KEY_FILE`, och håll nyckeln läsbar bara för
containern (inte `chmod 644`).
