# EagleShare

[English](README.md) | Deutsch

Selbst gehosteter Dienst zum Teilen von Dateien. Du lädst Dateien im Browser hoch und verschickst einen Link. Wer den Link hat, lädt sie ohne Konto herunter.

- Links mit einer oder mehreren Dateien, einzeln oder als ZIP
- Passwort und Ablaufdatum pro Link, beides optional
- Titel, Passwort, Ablaufdatum, Grenzen und die Dateien eines Links lassen sich später ändern, die Adresse des Links bleibt gleich
- Upload-Links, über die dir andere Dateien senden können, wahlweise mit Passwort, Ablaufdatum, Höchstgröße und Höchstzahl der Dateien
- Startseite mit Dateien, die du ausdrücklich veröffentlichst, sortiert in Ordner und mit Suche
- Große Dateien: Der Upload läuft nach einem Verbindungsabbruch von selbst weiter
- In der Verwaltung lässt sich jede Datei herunterladen, mehrere zusammen als ZIP, und mehrere Dateien lassen sich auf einmal löschen
- Die Verwaltung zeigt neue Dateien sofort an, ohne Neuladen
- Heller und dunkler Modus, auch auf dem Handy
- Oberfläche auf Deutsch oder Englisch, je nach Sprache des Browsers und auf jeder Seite umschaltbar
- Die Dateien liegen unter ihrem normalen Namen in einem Ordner deiner Wahl

## Starten

Du brauchst [Docker](https://docs.docker.com/get-started/get-docker/) mit Compose. Docker Desktop bringt beides mit.

1. Repository herunterladen und in den Ordner wechseln.
2. `.env.example` als `.env` kopieren.
3. In der `.env` mindestens diese beiden Werte setzen:

   ```ini
   ADMIN_PASSWORD='ein langes eigenes Passwort'

   # Windows
   UPLOAD_PATH='D:\Freigaben'
   # oder Linux
   UPLOAD_PATH='/srv/eagleshare'
   ```

4. Starten:

   ```sh
   docker compose up -d --build
   ```

Die Startseite liegt auf <http://localhost:28200>, die Verwaltung auf <http://localhost:28200/admin>.

Nach einer Änderung an der `.env` genügt `docker compose up -d`. Für ein Update: `git pull` und danach `docker compose up -d --build`.

## Mit Portainer starten

Portainer holt den Code aus diesem Repository und baut das Image selbst. Die `.env` brauchst du dafür nicht. Getestet mit Portainer CE 2.45.

1. **Stacks > Add stack** öffnen, als Namen `eagleshare` eintragen und **Repository** wählen.
2. Als Repository `https://github.com/eaglechlapf/eagleshare` angeben. In neueren Versionen geht das über **Create new source**.
3. **Repository reference**: `refs/heads/main`
4. **Compose path**: `docker-compose.yml` (ist schon vorgegeben)
5. Unter **Environment variables** mindestens `ADMIN_PASSWORD` und `UPLOAD_PATH` anlegen, ohne Anführungszeichen. Alle weiteren stehen unter [Einstellungen](#einstellungen).
6. **Deploy the stack** wählen. Der erste Start dauert etwas länger, weil das Image gebaut wird.

Darauf kommt es an:

- `UPLOAD_PATH` muss ein vollständiger Pfad auf dem Docker-Host sein, zum Beispiel `/srv/eagleshare`. Ein Pfad wie `./uploads` würde im Portainer-Container gesucht.
- Unter Windows mit Docker Desktop probierst du zuerst `D:\Freigaben`. Meldet Portainer einen ungültigen Pfad, nimm `/run/desktop/mnt/host/d/Freigaben`.
- Ein `$` im Passwort musst du als `$$` schreiben, sonst kommt es verändert an.
- Der Container `eagleshare-init-1` steht danach auf „exited - code 0“. Das ist richtig so, er wird nur beim Start gebraucht. Sein Log endet mit „Setup successful“.

Für ein Update öffnest du den Stack und wählst **Pull and redeploy**. Deine Dateien und Links bleiben erhalten.

## Dateien empfangen

Unter **Upload-Links** in der Verwaltung erstellst du einen Link, über den dir andere ohne Konto Dateien senden können. Alle Angaben sind optional:

- **Titel**. Besucher sehen ihn schon vor der Passwort-Eingabe. Was ankommt, landet in der Verwaltung in einem Ordner mit diesem Namen. Ohne Titel gibt es keinen Ordner.
- **Passwort** und **Ablaufdatum** wie bei Download-Links. Ein rechtzeitig begonnener Upload darf nach dem Ablauf noch fertig werden.
- **Größe pro Datei**. `MAX_FILE_SIZE` gilt zusätzlich.
- **Anzahl Dateien**, die insgesamt über diesen Link ankommen dürfen. Löschst du eine Datei, wird dadurch kein Platz für eine neue frei. Ohne Angabe nimmt ein Link 1000 Dateien an.

Nur du siehst die angekommenen Dateien und über welchen Link sie kamen. Besucher sehen weder die Dateien anderer noch ihre eigenen von früheren Besuchen. Geteilt wird nichts, bis du eine Datei veröffentlichst oder einen Download-Link dafür erstellst. Löschst du einen Upload-Link, bleiben die Dateien erhalten.

EagleShare prüft Dateien nicht auf Viren. Prüfe Dateien von Fremden, bevor du sie öffnest.

## Einstellungen

| Variable | Standard | Bedeutung |
|---|---|---|
| `ADMIN_PASSWORD` | – | Passwort der Verwaltung, mindestens 12 Zeichen. Pflicht. |
| `UPLOAD_PATH` | `./uploads` | Ordner auf dem Host für die Dateien, Windows- oder Linux-Pfad. |
| `PORT` | `28200` | Port auf dem Host. |
| `BIND_ADDRESS` | `0.0.0.0` | Adresse, an der der Port offen ist. `127.0.0.1` heißt: nur auf diesem Rechner. |
| `BASE_URL` | leer | Öffentliche Adresse für die Links, z. B. `https://dateien.example.com`. |
| `MAX_FILE_SIZE` | leer | Größte erlaubte Datei, z. B. `500MB` oder `2GB`. Leer heißt: keine Grenze außer dem freien Speicherplatz. |
| `NETWORK` | `eagleshare` | Name des Docker-Netzwerks. |
| `NETWORK_EXTERNAL` | `false` | `true`, wenn es das Netzwerk schon gibt, etwa das deines Reverse Proxys. |
| `TRUST_PROXY` | `false` | `true`, wenn EagleShare nur über einen Reverse Proxy erreichbar ist. |
| `PUID`, `PGID` | `1000` | Nur Linux: Benutzer und Gruppe, denen die Dateien gehören. |
| `TZ` | `Europe/Berlin` | Zeitzone für angezeigte Ablaufdaten. |

Unter Linux muss der Benutzer `PUID` im Upload-Ordner schreiben dürfen. Einen Ordner, den Docker neu anlegt, übergibt EagleShare ihm selbst. Bei einem Ordner mit Inhalt hilft `sudo chown 1000:1000 /srv/eagleshare`.

## Ins Internet stellen

Ohne HTTPS gehen Passwörter und Dateien unverschlüsselt durchs Netz. Stell deshalb einen Reverse Proxy davor, der HTTPS übernimmt, und öffne den Port 28200 nicht selbst nach außen. Unter Linux umgehen von Docker geöffnete Ports auch Firewalls wie `ufw`.

```ini
BASE_URL=https://dateien.example.com
BIND_ADDRESS=127.0.0.1
TRUST_PROXY=true
```

`TRUST_PROXY=true` darf nur zusammen mit `BIND_ADDRESS=127.0.0.1` stehen. Ist der Port auch direkt erreichbar, können Angreifer ihre Adresse fälschen und die Passwort-Sperre umgehen. Öffne die Verwaltung dann über die https-Adresse, denn über http merkt sich der Browser die Anmeldung nicht.

Läuft der Proxy selbst in Docker, trägst du sein Netzwerk bei `NETWORK` ein und setzt `NETWORK_EXTERNAL=true`. Das Ziel ist dann `http://eagleshare:28200`, sonst `http://127.0.0.1:28200`.

Beispiel für [Caddy](https://caddyserver.com), das sich selbst um das Zertifikat kümmert:

```
dateien.example.com {
	reverse_proxy 127.0.0.1:28200
}
```

Bei nginx sind drei Zeilen wichtig, weil es sonst Uploads über 1 MB ablehnt und alle Besucher gleich aussehen:

```nginx
location / {
    proxy_pass http://127.0.0.1:28200;
    client_max_body_size 16m;
    proxy_set_header X-Forwarded-For $remote_addr;
    proxy_set_header X-Forwarded-Proto $scheme;
}
```

## Sicherheit

- Der Container läuft ohne root, ohne Linux-Capabilities und mit schreibgeschütztem Dateisystem. Das Image enthält nur das Programm, keine Shell und keine weiteren Pakete.
- Vor dem Start läuft kurz der Dienst `init`. Er darf nur Besitzer ändern, hat kein Netzwerk und übergibt neu angelegte Ordner an den Benutzer ohne Rechte.
- Nach 10 falschen Passwörtern ist für 5 Minuten Schluss. Ein Browser, der schon einmal angemeldet war, wird von fremden Fehlversuchen nicht ausgesperrt.
- Unter Docker Desktop (Windows, macOS) und hinter einem Proxy ohne `TRUST_PROXY` sieht EagleShare meist alle Besucher unter derselben Adresse. Dann gilt die Sperre für alle gemeinsam: Fremde Fehlversuche können einen neuen Browser oder die Empfänger eines Links mit Passwort für 5 Minuten aussperren.
- Von einer öffentlichen Adresse sind höchstens 100 Verbindungen gleichzeitig möglich. Hinter einem Proxy muss dieser die Verbindungen pro Besucher begrenzen.
- Uploads über Upload-Links lassen immer mindestens 1 GB auf dem Datenträger frei. Ohne Grenzen für Größe und Anzahl kann ihn sonst jeder mit dem Link füllen. Setze deshalb Grenzen, wenn viele den Link kennen. Meldet der Datenträger seinen freien Platz nicht, funktionieren Upload-Links nur mit beiden Grenzen.
- Verknüpfungen und ähnliche Dateien, die Windows schon beim Öffnen des Ordners auswertet (etwa `.lnk`, `.url`, `desktop.ini`), werden mit der Endung `.blocked` gespeichert und heruntergeladen, wenn sie über einen Upload-Link kommen.
- Ein Download, der vor dem Ablauf des Links begonnen hat, darf noch fertig werden. Löschst du den Link oder änderst sein Passwort, bricht ein laufender ZIP-Download bei der nächsten Datei ab.
- Link-Passwörter werden nur als Hash gespeichert (PBKDF2). Links enthalten 128 Bit Zufall und sind nicht zu erraten.
- Das Admin-Passwort steht im Klartext in der `.env`. Schütze die Datei entsprechend. Alternativ liest EagleShare es aus der Datei, die `ADMIN_PASSWORD_FILE` nennt.

## Sichern

Zu einer Sicherung gehören der Ordner `UPLOAD_PATH` und das Docker-Volume `eagleshare_config` (in Portainer: Name des Stacks und `_config`) mit den Links und Einstellungen. `docker compose down -v` löscht dieses Volume und damit alle Links.

## Entwickeln

```sh
go test ./...
```

Das Programm nutzt nur die Standardbibliothek von Go. Die Oberfläche liegt in `web/` und braucht keinen Build-Schritt.

Die englischen Texte stehen direkt im Code, die Übersetzungen in `web/i18n/`. Für eine weitere Sprache legst du dort eine Datei an und trägst das Kürzel in `i18n.go` bei `languages` und `languageNames` ein. `go test` meldet fehlende Texte.

Bei jedem Pull Request und jeder Änderung auf `main` laufen die Tests. Außerdem wird der Code mit [govulncheck](https://pkg.go.dev/golang.org/x/vuln/cmd/govulncheck) auf bekannte Sicherheitslücken geprüft, und zwar mit der Go-Version aus dem Dockerfile.
