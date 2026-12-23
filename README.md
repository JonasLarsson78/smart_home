# go_api

Ett Go-API som styr Tuya-smartuttag lokalt i nätverket, med grupper, scheman (även efter
solen), timers och historik i MySQL.
Körs i Docker, med HTTPS och API-nycklar.

## Struktur

```
cmd/api/              # servern, graceful shutdown
cmd/apikey/           # verktyg: skapa / lista / spärra API-nycklar
cmd/user/             # verktyg: användare för frontend-appen (e-post + lösenord)
cmd/tuyasetup/        # kör synken mot Tuya-kontot direkt, med utskrift
internal/tuya/        # lokalt Tuya-protokoll (3.3, 3.4, 3.5) + nätverkssökning
internal/tuyacloud/   # Tuya moln-API (uttag, sensorer, namn och nycklar)
internal/govee/       # Govee moln-API (lampor från Govee Home-appen)
internal/plugsync/    # håller uttag och sensorer i databasen i takt med Tuya-appen
internal/sensors/     # tolkar sensorvärden (temperatur, luftfuktighet, batteri)
internal/plugs/       # uttag: på/av/växla/status/energi
internal/db/          # MySQL-anslutning + migreringar (internal/db/migrations/*.sql)
internal/store/       # alla SQL-frågor
internal/control/     # kör åtgärder på uttag och loggar dem som händelser
internal/jobs/        # bakgrund: scheman, timers, statusinsamling, sensoravläsning
internal/auth/        # API-nyckel-middleware (bara hashar av nycklarna sparas)
internal/alexa/       # Alexa-skill: modeller, Amazons signaturkontroll, intents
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

curl --cacert certs/cert.pem -H "Authorization: Bearer sk_..." https://localhost:8081/api/home/v1/hello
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

## Inloggning för frontend-appen

Användare loggar in med e-post och lösenord och får en token (`st_...`) som skickas precis som en
API-nyckel: `Authorization: Bearer <token>`. Token gäller i 30 dagar och förlängs varje gång den används.
Lösenord sparas bara som argon2id-hash och token bara som SHA-256-hash. Användare skapas bara med kommandot
nedan – ingen kan registrera sig själv.

```sh
npm run user -- create -email du@example.com -name Du   # frågar efter lösenord (minst 10 tecken)
npm run user -- list
npm run user -- passwd  -email du@example.com           # byt lösenord, loggar ut överallt
npm run user -- disable -email du@example.com           # spärra (enable häver), loggar ut överallt
npm run user -- logout  -email du@example.com           # logga ut alla enheter
npm run user -- delete  -email du@example.com
```

```js
// i frontend-appen
const res = await fetch(`${API}/api/home/v1/auth/login`, {
  method: "POST",
  headers: { "Content-Type": "application/json" },
  body: JSON.stringify({ email, password }),
});
const { token, user } = await res.json(); // spara token, t.ex. i localStorage
await fetch(`${API}/api/home/v1/plugs`, { headers: { Authorization: `Bearer ${token}` } });
```

Appens adresser måste stå i `CORS_ORIGINS` i `.env` (kommaseparerat), t.ex.
`CORS_ORIGINS=http://localhost:5173,https://min-app.vercel.app`. Efter 10 misslyckade inloggningar på
15 minuter (per IP-adress och per e-post) svarar login 429 med `Retry-After`. Händelser som görs via appen
loggas med användaren (`client_id` = `u<id>`).

**När appen ligger på Vercel** körs den i webbläsaren på din telefon/dator och anropar API:t direkt därifrån.
API:t måste då nås med ett certifikat som webbläsaren litar på – det självsignerade fungerar inte – t.ex. via
`https://engelskagangen.ddns.net/api/home/v1` via aaPanel. Se *Publikt via aaPanel (nginx)*.

## Uttag (Tuya)

Lägg till uttaget i Smart Life-/Tuya-appen – sedan dyker det upp i API:t av sig självt.

1. Lägg Tuya-projektets uppgifter och ditt hemnät i `.env`:
   ```
   TUYA_ACCESS_ID=...
   TUYA_ACCESS_SECRET=...
   TUYA_REGION=us             # Western America = us, Central Europe = eu
   LAN_SUBNET=192.168.1.0/24  # där uttagen finns
   ```
2. Starta API:t. Var 10:e minut (`TUYA_SYNC_INTERVAL`) och vid start hämtas uttagen från Tuya-kontot:
   - **nya uttag** läggs till och letas upp i nätverket (först via uttagens sändningar, sedan
     genom att prova nyckeln mot allt med Tuya-porten 6668 öppen – fungerar även i Docker)
   - **uttag som fått ny IP-adress** eller **parats om** (ny local key) hittas igen
   - hittas ett uttag inte (t.ex. strömlöst) provas det igen efter 2 minuter
   - **namnbyten i appen** följer med – men ett namn du satt via `PATCH /plugs/{id}` behålls

   Vill du inte vänta: `POST /plugs/sync` eller `npm run setup` (samma sak, med utskrift).
   Pågår redan en synk väntar anropet på den och får dess resultat.

Själva styrningen går alltid lokalt – molnet används bara för att hitta uttag och deras nycklar.

### När ett uttag inte svarar

Wi-Fi-uttag tappar nätverket en stund ibland (energisparläge, eller när de kopplar upp sig igen) –
oftast i någon minut, ibland upp till 10. API:t hanterar det så här:

- **Nya försök direkt:** varje anrop provas upp till 3 gånger på några sekunder.
- **Letar efter uttaget:** slutar ett uttag svara startar en synk direkt (högst en per minut), ifall
  det fått ny IP-adress. Loggen säger *"Uttag 1 (Kontor - Fönster) svarar inte – letar efter det på nätverket"*.
- **Scheman, timers och Alexa ger inte upp:** uttag och lampor som inte svarade provas igen var 30:e
  sekund i upp till 15 minuter. Har uttaget styrts av något annat under tiden (appen, ett annat schema)
  lämnas det ifred, och ett nyare kommando tar över ett äldre (säger du "on" och sedan "off" till Alexa
  medan uttaget är borta blir det av). IR-knappar trycks inte igen.
- **Offline-läge:** `GET /plugs` visar `"online": false` och `"offline_since"` (när det slutade svara);
  felet säger t.ex. *"uttaget svarar inte – offline sedan 20:30"*. I grupper finns `offline_since` per uttag.
- **Offline även i Tuya-appen:** synken frågar Tuya-molnet först. Är uttaget offline där också har det
  tappat Wi-Fi eller strömmen – då letar synken inte efter det på nätverket, och anrop ger upp efter
  ett kort försök (3 s) med felet *"uttaget är offline sedan 20:30, även i Tuya-appen – kontrollera att
  det har ström och Wi-Fi"*. `GET /plugs` visar då `"offline_in_app": true`. Synken kollar igen
  varannan minut tills uttaget är tillbaka.

```sh
curl -k -H "Authorization: Bearer sk_..." https://localhost:8081/api/home/v1/plugs
curl -k -H "Authorization: Bearer sk_..." -X POST https://localhost:8081/api/home/v1/plugs/1/toggle
```

Så här ser det ut när uttag 2 är offline även i Tuya-appen och uttag 3 bara har slutat svara
(`GET /plugs`, förkortat):

```json
[
  {"id": 1, "name": "Kontor - Fönster", "online": true, "offline_since": null, "on": true, "power_w": 12.4},
  {"id": 2, "name": "Sovrum - Jonas", "online": false, "offline_since": "2026-12-13T20:54:40+01:00",
   "offline_in_app": true, "on": null, "error": "offline även i Tuya-appen – kontrollera ström och Wi-Fi"},
  {"id": 3, "name": "Sovrum - Fönster", "online": false, "offline_since": "2026-12-13T21:02:11+01:00",
   "on": null, "error": "svarar inte"}
]
```

Att styra ett uttag som inte svarar ger `502`:

```json
{"error": "uttaget är offline sedan 20:54, även i Tuya-appen – kontrollera att det har ström och Wi-Fi"}
```

En grupp där bara en del svarar ger `200` med ett resultat per uttag (`502` om inget svarade).
`POST /plugs/sync` listar uttag som är offline i appen under `"offline"`. Alla exempel finns som
*Examples* i Postman-collectionen.

## Sensorer (termometrar)

Termometrar i Tuya-/Smart Life-appen (kategori `wsdcg`) läggs till av samma synk som uttagen, och
namnbyten i appen följer med. Batterisensorer sover och svarar inte i det lokala nätverket, så deras
värden läses från **Tuya-molnet** var `SENSOR_INTERVAL` (5m) – ett anrop för alla sensorer – och sparas
i `sensor_readings`. Det kräver internet och att Tuya-projektet är aktivt.

```sh
curl -k -H "Authorization: Bearer sk_..." https://localhost:8081/api/home/v1/sensors
# [{"id":1,"name":"Vardagsrum - Termometer","online":true,"temperature_c":23.4,"humidity_pct":27,"battery":"high","time":"..."}]
```

`time` är när API:t senast läste värdet från molnet.

## Databas (MySQL)

Anslutningen ställs in i `.env` (`DB_HOST`, `DB_PORT`, `DB_USER`, `DB_PASSWORD`, `DB_NAME`, `DB_TLS`,
`DB_TLS_CA`). Databasen och alla tabeller skapas automatiskt när API:t startar.

| Tabell        | Innehåll                                             |
|---------------|------------------------------------------------------|
| `plugs`       | uttagen (namn, device id, local key, ip, version)     |
| `api_clients` | API-nycklar (bara hash)                              |
| `users`       | användare för frontend-appen (lösenord som argon2id-hash) |
| `user_sessions` | inloggningar (bara hash av token), gäller 30 dagar  |
| `plug_events` | händelselogg: varje på/av/växla, av vem och resultat |
| `plug_status` | statushistorik, sparas var `POLL_INTERVAL` (1m)      |
| `schedules`   | återkommande scheman                                 |
| `timers`      | engångstimers                                        |
| `plug_groups`, `plug_group_members` | grupper av uttag (t.ex. ett rum) |
| `sensors`     | sensorer från appen (t.ex. termometrar)              |
| `sensor_readings` | temperatur, luftfuktighet, batteri var `SENSOR_INTERVAL` (5m) |

Statushistorik äldre än `STATUS_RETENTION_DAYS` (90) och sensorvärden äldre än
`SENSOR_RETENTION_DAYS` (365) rensas automatiskt.

Integrationstester mot en riktig MySQL:
```sh
docker run -d --rm --name mysql-test -e MYSQL_ROOT_PASSWORD=test -p 127.0.0.1:3399:3306 mysql:8.4
TEST_DB_HOST=127.0.0.1 TEST_DB_PORT=3399 TEST_DB_PASSWORD=test go test ./internal/store
docker stop mysql-test
```

## Routes

Alla routes ligger under **`/api/home/v1`** – sökvägarna nedan är relativa till det, t.ex. `GET /api/home/v1/plugs`.
Undantagen är `/healthz` och `POST /alexa`, som ligger direkt på roten (båda finns också under `/api/home/v1`, för reverse proxyn).
Alla utom `/healthz`, `/api/home/v1/healthz`, `/alexa`, `/api/home/v1/alexa` och `/auth/login` kräver
`Authorization: Bearer <api-nyckel eller inloggningstoken>`.
`{id}` är uttagets nummer eller namn. Gamla sökvägar utan `/api/home/v1` ger 404 med en hänvisning till den nya.

**Postman:** importera `postman/smart_home.postman_collection.json` (alla routes med exempel; under
*Examples* finns svar för uttag som är offline – se *När ett uttag inte svarar*). Har du importerat den
tidigare: importera igen för att få de nya exemplen. Sätt
collection-variabeln `apiKey` till din nyckel – helst som *Current value*, så följer den inte med om
collectionen exporteras – och stäng av *SSL certificate verification* (självsignerat certifikat).

| Metod  | Path                          | Beskrivning                                           |
|--------|-------------------------------|-------------------------------------------------------|
| GET    | `/healthz`                    | Health check (öppen, även som `/api/home/v1/healthz`)      |
| POST   | `/auth/login`                 | `{"email":"...","password":"..."}` → `{"token","expires_at","user"}` (ingen nyckel krävs) |
| POST   | `/auth/logout`                | Loggar ut token i anropet                             |
| GET    | `/auth/me`                    | Vem token tillhör (användare eller API-nyckel)        |
| GET    | `/hello?name=...`             | Testa att nyckeln fungerar                            |
| GET    | `/plugs`                      | Lista uttag med läge (på/av, watt, `online`, `offline_since`) – frågar alla samtidigt |
| POST   | `/plugs/sync`                 | Hämta nya/flyttade uttag från Tuya-appen nu           |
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
| GET    | `/sensors`                    | Sensorer med senaste värden (temperatur, luftfuktighet, batteri) |
| GET    | `/sensors/{sid}`              | En sensor (nummer eller namn)                         |
| PATCH  | `/sensors/{sid}`              | `{"name":"..."}` – behålls även om namnet ändras i appen |
| GET    | `/sensors/{sid}/history`      | Värden över tid, `?hours=24` (max 2160)               |
| GET    | `/sensors/{sid}/stats`        | Lägsta/högsta/medel per dag, `?days=7` (max 365)      |
| GET    | `/ir`                         | IR-apparater (TV, Apple TV ...) från Smart Life – se *IR-apparater* |
| GET    | `/ir/{iid}`                   | En IR-apparat (nummer eller namn)                     |
| PATCH  | `/ir/{iid}`                   | `{"name":"..."}` – behålls även om namnet ändras i appen |
| POST   | `/ir/{iid}/on` `/off`         | Skicka av/på-koden (Power)                            |
| POST   | `/ir/{iid}/keys/{key}`        | Tryck på en knapp: `menu`, `ok`, `mute`, `hdmi1` ... eller `power` |
| POST   | `/ir/{iid}/command`           | Valfritt Tuya-kommando: `{"code":"volume_control","value":1}` |
| GET    | `/lights`                     | Lampor från Govee Home-appen med läge – se *Lampor (Govee)* |
| POST   | `/lights/sync`                | Hämta lampor från Govee-kontot nu (görs annars var 10:e minut) |
| GET    | `/lights/{lid}`               | En lampa (nummer eller namn) med läge                 |
| PATCH  | `/lights/{lid}`               | `{"name":"..."}` – behålls även om namnet ändras i appen |
| POST   | `/lights/{lid}/on` `/off` `/toggle` | Tänd, släck eller växla                         |
| POST   | `/lights/{lid}/set`           | `{"on":true,"brightness":40,"color":"#ff8800"}` eller `{"kelvin":2700}` – valfria fält |
| GET    | `/groups`                     | Lista grupper med läge – gruppen är på om något uttag är på |
| POST   | `/groups`                     | `{"name":"Kontor","icon":"🖥️","icon_color":"#f59e0b","alexa_name":"office","plugs":[1,"Taklampa"],"ir":[...],"lights":[...]}` |
| GET    | `/groups/{gid}`               | Gruppen med läget för varje uttag                     |
| PATCH  | `/groups/{gid}`               | `{"name":"..."}`, `{"icon":"..."}`, `{"icon_color":"#0af"}`, `{"alexa_name":"office"}` (`""` tar bort) och/eller `{"plugs":[...]}` / `{"ir":[...]}` / `{"lights":[...]}` (ersätter) |
| DELETE | `/groups/{gid}`               | Ta bort gruppen (uttagen påverkas inte)               |
| POST   | `/groups/{gid}/on` `/off` `/toggle` | Styr alla uttag och lampor i gruppen samtidigt, och IR-apparaternas knappar i tur och ordning |
| GET    | `/groups/{gid}/history`       | Händelser som gjorts via gruppen                      |
| GET    | `/groups/{gid}/schedules`     | Gruppens scheman                                      |
| POST   | `/groups/{gid}/schedules`     | `{"action":"off","time":"23:00","days":["alla"]}`     |
| GET    | `/groups/{gid}/timers`        | Gruppens väntande timers                              |
| POST   | `/groups/{gid}/timers`        | `{"action":"off","in_minutes":120}`                   |

`{gid}` är gruppens nummer, namn eller `alexa_name`, utan hänsyn till stora/små bokstäver (`TV`, `tv` och
`office` fungerar alla; ett exakt namn går först). `icon` är fri text (högst 64 tecken): en emoji (`"🛋️"`) eller
namnet på en ikon i appens ikonbibliotek (t.ex. `"sofa"` i Lucide) – appen bestämmer hur den visas.
`icon_color` är en hexfärg: `#rgb`, `#rrggbb` eller `#rrggbbaa` (sparas med små bokstäver).
`alexa_name` är namnet Alexa känner igen gruppen på, på engelska (t.ex. `"office"` för Kontor) – se *Alexa*.
Det måste vara unikt; utan det används gruppens namn.
Toggle på en grupp släcker allt om något är tänt, annars tänds allt.
Grupper kan också innehålla IR-apparater, med egna knappar för på och av – se *IR-apparater* – och
lampor från Govee – se *Lampor (Govee)*.
Scheman och timers för grupper ändras/tas bort via `/schedules/{sid}` och `/timers/{tid}`, precis som för uttag,
och följer gruppens aktuella uttag. Tas gruppen bort försvinner även dess scheman och timers.

Dagar i scheman: `mon`–`sun` (eller `mån`–`sön`), `weekdays`/`vardagar`, `weekend`/`helg`, eller tomt = alla dagar.

**Scheman efter solen:** `"sun": "sunrise"` / `"sunset"` (eller `"soluppgång"` / `"solnedgång"`) i stället för `"time"`,
med valfri `"offset_minutes"` (−180 till 180; −30 = 30 min före). Tiderna räknas ut lokalt från `LATITUDE`/`LONGITUDE`
i `.env` – ingen extern tjänst. Dagar utan soluppgång/solnedgång (midnattssol, polarnatt) hoppas över.
Alla scheman visar `next_run`.

## IR-apparater (TV, Apple TV ...)

En IR-dosa (Tuya "Smart IR", kategori `wnykq`) styr apparater med IR. Lägg till apparaterna under dosan i
Smart Life-appen (t.ex. TV → LG); de hämtas sedan av synken (`POST /plugs/sync`, och automatiskt) och syns
i `GET /ir` med namnet från appen. De styrs via Tuya-molnet med Tuyas vanliga kommandon (gratis – den
betalda *IR Control Hub Open Service* behövs inte).

IR skickar bara koder: API:t vet aldrig om TV:n är på, och många apparater har samma kod för av och på.

**Knappar:** `power` (av/på-koden) eller apparatens övriga knappar, t.ex. `menu`, `ok`, `mute`, `back`,
`exit`, `input`, `hdmi1`–`hdmi4`, `play`, `pause` (Tuyas `option`). Volym, kanal och piltangenter via
`POST /ir/{iid}/command`: `{"code":"volume_control","value":1}`, `{"code":"channel_control","value":-1}`,
`{"code":"direction","value":"up"}`.

**I grupper** får varje IR-apparat egna knappar för *på* och *av*, som trycks i tur och ordning (en kod i
taget, 0,4 s isär). På så sätt blir *på* och *av* två olika automationer, som också fungerar med scheman,
timers och Alexa. Exempel: Apple TV väcks med Menu (då startar allt via HDMI-CEC), och TV:ns
Power stänger av allt:

```json
POST /api/home/v1/groups
{"name": "TV", "alexa_name": "tv", "ir": [
  {"id": "TV Box", "on": ["menu"], "off": "none"},
  {"id": "TV",     "on": "none",   "off": ["power"]}
]}
```

`"on"`/`"off"` är en knapp, en lista med knappar (högst 10) eller `"none"`. Utelämnas de, eller anges
bara apparatens nummer eller namn (`"ir": ["TV"]`), blir det `power`. Toggle på en grupp med bara
IR-apparater räknas som *på*. IR-händelser loggas inte i historiken (bara uttag).

## Lampor (Govee)

Lampor från Govee Home-appen, t.ex. en lamplist bakom TV:n, styrs via Govees moln (gratis). Skaffa en
API-nyckel i appen: profilen (gubben) → kugghjulet → *Apply for API Key*; den kommer på mejl. Lägg den i
`.env` som `GOVEE_API_KEY`. Lamporna (allt i kontot som kan tändas och släckas) hämtas sedan vid start och
var 10:e minut, eller direkt med `POST /lights/sync`, och syns i `GET /lights` med namnet från appen.

```json
GET /api/home/v1/lights
[{"id": 1, "name": "TV Backlight 3 Lite", "device": "1D:AB:...", "sku": "H6099",
  "online": true, "on": true, "brightness": 60, "color": null, "kelvin": 3700}]
```

`color` (`"#rrggbb"`) och `kelvin` (färgtemperatur, 2000–9000) visar vad lampan lyser med just nu – den
ena är `null`. `brightness` är 1–100 %. Kunde läget inte läsas är fälten `null` och `error` förklarar.
Läget sparas i 10 s, eftersom Govee bara tillåter omkring 10 000 anrop per dygn.

**I grupper** följer lampan gruppen: den tänds när gruppen slås på och släcks när den slås av. Med
`brightness`, `color` eller `kelvin` ställs den in när gruppen slås på (utan dem behåller den sin
inställning). Toggle släcker gruppen om något uttag eller någon lampa är tänd.

```json
PATCH /api/home/v1/groups/TV
{"lights": [{"id": "TV Backlight 3 Lite", "brightness": 40, "kelvin": 2700}]}
```

`"lights"` kan också vara bara nummer eller namn: `"lights": [1]`. `GET /groups` visar inte lampornas
läge (det skulle kosta Govee-anrop varje gång); `GET /groups/{gid}` gör det. Lamphändelser loggas inte i
historiken (bara uttag).

Govee-molnet tar ofta 6–8 s på sig att svara. Hinner det inte svara innan anropet måste svara körs
kommandot klart i bakgrunden i stället för att avbrytas: lampan räknas som lyckad med `"pending": true`,
och misslyckas det till slut står det i loggen (*"Lampan … Govee svarade till slut med fel"*). Alexa väntar
högst 4 s på lampor, så att hon svarar i god tid före sin egen gräns på ungefär 8 s; API-anrop, scheman
och timers väntar så länge de kan.

## Alexa

### Det här kan du säga

Skillen heter **house panel** och förstår engelska. Börja med *"Alexa, ask house panel …"*, eller säg
*"Alexa, open house panel"* och sedan bara frasen. I konsolens Test-flik skriver du samma sak utan "Alexa".

| Du säger | Alexa svarar |
|---|---|
| *"Alexa, open house panel"* | "House panel is ready. Ask me if your server is online, or to turn a group on or off." |
| *"Alexa, ask house panel is the server running"* | "Your server is online" (eller "…is not responding") |
| *"Alexa, ask house panel to turn on the office"* | "Turned Kontor on" |
| *"Alexa, ask house panel to turn off the office"* | "Turned Kontor off" |
| *"Alexa, ask house panel for help"* | hjälptext |
| *"stop"* / *"cancel"* (när skillen lyssnar) | "Goodbye" |

För grupperna fungerar *turn on {grupp}*, *turn on the {grupp}*, *switch on {grupp}*, *switch {grupp} on*
och *turn {grupp} on* (och samma sak med *off*). `{grupp}` är gruppens `alexa_name`, eller annars
dess namn. Så här ser det ut nu (`GET /api/home/v1/groups` visar aktuella namn):

| Grupp | Säg |
|---|---|
| Kök | kitchen |
| Kontor | office |
| Sovrum | bedroom |
| TV | tv |
| Utomhus | outside |
| Vardagsrum | living room |

Svarar inte allt säger Alexa vad som inte svarade, t.ex. "Turned Vardagsrum off, but Vardagsrum - Vitrinskåp
didn't answer. I'll keep trying for a few minutes" (fler än tre: "… but 4 devices didn't answer"); loggen
visar felet för varje enhet. Uttag och lampor som inte svarade provas igen var 30:e sekund i upp till
15 minuter, som för scheman – se *När ett uttag inte svarar*. Hittar hon ingen grupp
säger hon "I couldn't find a group called …" och loggen visar vad hon hörde. Säger du bara *"turn on"*
frågar hon "Which group?".

Ny grupp: ge den ett engelskt `alexa_name` (`PATCH /groups/{gid}` `{"alexa_name":"garage"}`) – då fungerar
*"turn on the garage"* direkt, utan ändring i Alexa-konsolen.

### Så fungerar det

`POST /alexa` (och samma sak på `POST /api/home/v1/alexa`, för reverse proxyn) är endpointen för en egen
Alexa-skill (Custom model, "Provision your own"). Den kräver ingen API-nyckel – Alexa kan inte skicka en. I stället kontrolleras
varje anrop enligt Amazons krav: certifikatadressen (`SignatureCertChainUrl`), certifikatkedjan
(giltighet, SAN `echo-api.amazon.com`, betrodd rot), signaturen (`Signature-256`) mot den råa bodyn,
att tidsstämpeln är högst 150 s gammal och att skill-id:t stämmer med `ALEXA_SKILL_ID`.

| Alexa skickar | Svar |
|---|---|
| LaunchRequest | "House panel is ready. Ask me if your server is online, or to turn a group on or off." |
| `GetServerStatusIntent` | "Your server is online" / "Your server is not responding" (pingar databasen) |
| `TurnOnGroupIntent` / `TurnOffGroupIntent` | slår på/av gruppen i sloten `group` (uttag, IR-apparater och lampor): "Turned Kontor on" (loggas med källan `alexa`) |
| `AMAZON.HelpIntent` | kort hjälptext |
| `AMAZON.StopIntent` / `AMAZON.CancelIntent` | "Goodbye", avslutar |
| annan intent | "Sorry, I can't do that yet" |
| SessionEndedRequest | tomt svar |

Ny intent: lägg till en `case` i `internal/alexa/skill.go` och ett fält för tjänsten den behöver.
Intenterna måste också finnas i skillens interaktionsmodell i Alexa-konsolen (*Build* → *Interaction
Model*, sedan *Build Model*):

- `GetServerStatusIntent`, t.ex. "is the server running".
- `TurnOnGroupIntent` och `TurnOffGroupIntent`, båda med en slot `group` av typen `AMAZON.SearchQuery`
  (fritext) och exempelfraser som "turn on {group}", "turn on the {group}" (respektive off).
  Alexa skickar det hon hörde, och API:t letar upp gruppen bland de grupper som finns just nu: först
  på `alexa_name`, sedan på namnet, utan hänsyn till stora/små bokstäver, ett inledande "the", mellanslag
  och punkter (Alexa skriver ofta "tv" som "t.v." eller "t. v.").
  Nya grupper behöver alltså inte läggas in i konsolen – ge dem bara ett engelskt `alexa_name`, eftersom
  Alexa (engelska) hör svenska namn dåligt. Saknas gruppen frågar skillen "Which group?".

**Testa lokalt:** sätt `ALEXA_SKIP_VERIFY=true` (bara lokalt – varnar i loggen), byt
`DITT-SKILL-ID` i `examples/alexa-server-status.json` och kör:

```sh
curl -k -X POST -H "Content-Type: application/json" \
  --data @examples/alexa-server-status.json https://localhost:8081/alexa
```

`examples/alexa-group-on.json` slår på gruppen `kontor` på samma sätt – byt namnet mot en av dina grupper.

Alexa kräver HTTPS på port 443 med ett giltigt certifikat – se *Publikt via aaPanel (nginx)*. Endpoint i
Alexa-konsolen: `https://engelskagangen.ddns.net/api/home/v1/alexa`, med *"My development endpoint has a
certificate from a trusted certificate authority"*.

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
| `TUYA_ACCESS_ID/_SECRET/_REGION` | – | Tuya-projektet, för att hitta uttag och nycklar |
| `LAN_SUBNET`    | –                  | hemnätet där uttagen letas, t.ex. `192.168.1.0/24` |
| `TUYA_SYNC_INTERVAL` | `10m`         | hur ofta nya uttag och sensorer hämtas från appen (`0` = av) |
| `SENSOR_INTERVAL` | `5m`             | hur ofta sensorer läses från Tuya-molnet (`0` = av) |
| `SENSOR_RETENTION_DAYS` | `365`      | hur länge sensorvärden sparas                 |
| `CORS_ORIGINS`  | –                  | frontend-appens adresser, t.ex. `http://localhost:5173,https://min-app.vercel.app` |
| `GOVEE_API_KEY` | –                  | aktiverar lampor från Govee Home-appen          |
| `API_PREFIX`    | `/api/home/v1`     | där API:ts routes ligger                       |
| `API_OLD_PREFIXES` | `/api/v1`       | gamla prefix som fortfarande fungerar, kommaseparerat (`""` = inga) |
| `ALEXA_SKILL_ID` | –                 | aktiverar `POST /alexa` för Alexa-skillen        |
| `ALEXA_SKIP_VERIFY` | `false`        | hoppar över Amazons signaturkontroll – **bara** för lokal test med curl |

`.env` läses automatiskt (både lokalt och av docker compose). Den checkas inte in.

## Adresser och flera API:er

Alla routes ligger under `/api/home/v1` (`API_PREFIX`). `home` är det här API:ts namn, så fler
API:er på samma adress får egna prefix, t.ex. `/api/media/v1`. Nginx skickar varje prefix till sitt
eget program, och varje API har sin egen version (`v1`, `v2` ...).

Det gamla `/api/v1` fungerar fortfarande (`API_OLD_PREFIXES`) och svarar med `Deprecation: true`. Byt
till `/api/home/v1` i frontenden och i Alexa-konsolen (*Endpoint*:
`https://engelskagangen.ddns.net/api/home/v1/alexa`), och stäng sedan av det gamla med
`API_OLD_PREFIXES=` i `.env`.

Nginx-regeln för `/api/home/` läggs till med `sudo sh ~/setup-go-api-home.sh`.

## HTTPS i produktion

### Publikt via aaPanel (nginx)

aaPanels nginx tar emot port 443 och har Let's Encrypt-certifikatet. `https://engelskagangen.ddns.net/`
går till dev-sidan som vanligt, och allt under `/api/home/v1` skickas vidare till containern på port 8081 –
även Alexa (`/api/home/v1/alexa`). I aaPanel, *Website* → sajten:

1. **SSL** → *Let's Encrypt* → bocka i domänen → *Apply* (port 80 i routern måste gå till servern),
   slå sedan på *Force HTTPS*.
2. **Reverse proxy** → *Add reverse proxy*:
   - *Proxy name*: `go_api`
   - *Proxy directory*: `/api/home/v1`
   - *Target URL*: `https://127.0.0.1:8081`
   - *Sent domain*: `$host`
   - Spara. Den längre sökvägen vinner över den befintliga `/api`-regeln (Node-API:t på 9090), som
     fortfarande får allt annat under `/api`.

Ingen handredigering av konfigurationsfilen behövs. nginx kontrollerar inte API:ts självsignerade
certifikat, och trafiken stannar på datorn.

API:t litar på `X-Real-IP` bara när anropet kommer från samma dator eller Dockers nät (127.0.0.0/8,
::1, 172.16.0.0/12), så inloggningsspärren och loggen ser klientens riktiga adress och ingen utifrån
kan fejka den. Testa utifrån: `curl https://engelskagangen.ddns.net/api/home/v1/hello` ger 401 (nyckel
saknas) och `curl -X POST https://engelskagangen.ddns.net/api/home/v1/alexa` ger 400 (signatur saknas).
502 = containern kör inte på 8081.

Frontenden kan då använda `https://engelskagangen.ddns.net/api/home/v1` med ett riktigt certifikat, och
portforwardingen av 8081 i routern behövs inte längre.

### Eget certifikat

`make certs` ger ett självsignerat certifikat – bara för utveckling. I produktion: använd ett riktigt
certifikat (t.ex. Let's Encrypt) via `TLS_CERT_FILE`/`TLS_KEY_FILE`, och håll nyckeln läsbar bara för
containern (inte `chmod 644`).
