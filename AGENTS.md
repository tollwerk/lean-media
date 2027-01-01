# Anweisungen für KI-Agenten

Dieses Projekt folgt den [tollwerk guidelines](https://code.tollwerk.net/tollwerk/guidelines). Sie sind verbindlich für Menschen und KI-Agenten. Vor jeder Änderung lesen; lokal liegen sie unter `~/projects/guidelines/guidelines/`.

## Profile

Dieses Projekt übernimmt die Basis der guidelines und dieses Profil, wie in `guidelines.json` eingestellt:

- `go`

## Über dieses Projekt

lean-media analysiert Bilder, Vektorgrafiken, Video und Audio und erzeugt die kleinsten Dateien bei gleicher wahrgenommener Qualität, als Befehl auf der Kommandozeile und als Dienst. Die [Spezifikation](docs/spec.md) ist verbindlich. README, Changelog, Spezifikation, Code und Commit-Nachrichten sind Englisch, diese Datei ist Deutsch. Die Prüfungen laufen mit `php ~/projects/guidelines/bin/guidelines gate`.

## Regeln dieses Projekts

- **Keine Go-Module von Dritten.** Das Programm kommt mit der Standardbibliothek aus; jedes Werkzeug zum Kodieren läuft als eigenes Programm im Image.
- **Werkzeuge laufen ohne Shell,** mit festen Argumenten, eigenem temporärem Ordner und Zeitlimit, allein über das Paket `internal/run`.
- **Die Eingabe wird nie verändert.** Jedes Ergebnis ist eine neue Datei.
- **Tests ohne Werkzeuge** nutzen das Test-Double aus `internal/run/runtest`; Tests, die die Werkzeuge brauchen, tragen das Build-Tag `integration` und laufen im Image.
- **Lizenzen im Image:** pngquant steht unter GPL-3.0 und läuft als eigenes Programm; lean-media selbst steht unter MIT (Freigabe von Joschi vom 22.12.2026). Jedes weitere Werkzeug unter einer Copyleft-Lizenz braucht eine Freigabe.
- **Quellen im Image:** `/usr/share/licenses` enthält die Lizenztexte der selbst gebauten Teile, die Liste der Quellen und ein schriftliches Angebot für den vollständigen Quelltext aller Teile unter GPL oder LGPL (Freigabe von Joschi vom 22.12.2026). Ein neues Werkzeug bringt seinen Lizenztext und seine Quelle dorthin mit.
- **Aktualisierungen:** Renovate hebt die Versionen an. `docker/pins.sh` führt danach Commit, Prüfsummen und die Versionsangaben in `docker/SOURCES.md`, `README.md` und `docs/spec.md` nach; nach einer Änderung von Hand das Skript selbst ausführen. Ein weiteres selbst gebautes Werkzeug braucht einen Eintrag in `renovate.json` und im Skript.
- **Stückliste:** Die Pipeline baut das Image, testet es und meldet seine SBOM über die Komponente `sbom` an Dependency-Track (Wunsch von Joschi vom 22.12.2026).

## Abweichungen von den guidelines

Keine. Eine Abweichung braucht die Freigabe des Maintainers und steht hier mit ihrem Grund.
