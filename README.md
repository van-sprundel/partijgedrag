# Partijgedrag

<img width="2880" height="1800" alt="Home" src="docs/screenshots/01-home.png" />

Partijgedrag is a web application that provides insight into the voting behavior of political parties in the Dutch parliament. It was originally created by Elwin Oost, later rebuilt in TypeScript, and has now become a final implementation that runs as a single Go binary.

## Project Structure

- `cmd/partijgedrag/`: The CLI entry point with `migrate`, `ingest`, `sync`, `status`, `maintenance`, `inspect`, and `serve` subcommands.
- `internal/`: Ingestion pipelines (Tweede Kamer OData), analysis queries, motion categorization, and the server-rendered web UI.
- `deploy/systemd/`: Unit files for running the server and a recurring sync on a plain Linux host.
- `docker-compose.yml`: The PostgreSQL database for local development.

## Screenshots

<details>
<summary>Home, moties, stemwijzer, analysepagina's en lokaal</summary>

Recente stemmingen, met de totalen over de hele dataset.

<img alt="Home" src="docs/screenshots/01-home.png" />

Alle moties, filterbaar op onderwerp en kabinetsperiode.

<img alt="Moties" src="docs/screenshots/02-moties.png" />

De stemuitslag van een motie per partij, met zetels en de besluiten eromheen.

<img alt="Motie" src="docs/screenshots/03-motie.png" />

De stemwijzer kan beginnen met filters op periode, onderwerpen en partijen.

<img alt="Stemwijzer instellingen" src="docs/screenshots/04-stemwijzer-instellingen.png" />

Daarna zijn de stellingen echte moties, met de letterlijke verzoekt-tekst.

<img alt="Stemwijzer stellingen" src="docs/screenshots/05-stemwijzer-stellingen.png" />

De uitslag krijgt een vast adres en is deelbaar.

<img alt="Stemwijzer resultaat" src="docs/screenshots/06-stemwijzer-resultaat.png" />

Hoe vaak partijen hetzelfde stemmen.

<img alt="Partijgelijkenis" src="docs/screenshots/07-partijgelijkenis.png" />

Eén partij uitgelicht, per onderwerp.

<img alt="Partijfocus" src="docs/screenshots/08-partijfocus.png" />

Stemgedrag van de coalitie tegenover de oppositie.

<img alt="Coalitie" src="docs/screenshots/09-coalitie.png" />

Provincies, waterschappen en gemeenten, met moties uit Open Besluitvorming.

<img alt="Provincies" src="docs/screenshots/10-provincies.png" />

Elke provincie, elk waterschap en elke gemeente heeft een eigen stemwijzer.

<img alt="Stemwijzer Limburg" src="docs/screenshots/11-stemwijzer-limburg.png" />

</details>

## Development Setup

### Prerequisites

- [Go](https://go.dev/) (see `go.mod` for the version)
- [Podman](https://podman.io/) or Docker, with compose
- [just](https://github.com/casey/just) and [lefthook](https://lefthook.dev/) for the development workflow

### Quick start

```bash
just install   # git hooks + Go dependencies
just dev       # start the database, apply migrations, serve web + API
```

The server runs on `http://localhost:3001`. Configuration is read from environment variables; see `.env.example` for the defaults.

### Testing

Run `go test ./...` for unit tests. To include voting and page integration tests, set `TEST_DATABASE_URL` to a PostgreSQL test database where the role can create schemas.

### Loading data

The database starts empty. Fetch parties, motions, and votes from the Tweede Kamer open data API, and categorize motions, with:

```bash
go run ./cmd/partijgedrag sync tweedekamer
```

The first full sync takes a while; rerunning it is incremental. See `go run ./cmd/partijgedrag` for all commands, including ingestion status and data-quality tooling.

#### Gemeenten, provincies and waterschappen (pilot)

Source keys come from <https://openbesluitvorming.nl/api/sources>; any gemeente, provincie or waterschap is accepted. Only sources that publish votes per fractie end up in the stemwijzer (in November 2026: Provincie Limburg and Waterschap Hollandse Delta, besides Utrecht and Nijmegen).

```bash
go run ./cmd/partijgedrag sync openbesluitvorming --source=utrecht,provincie_limburg,hollandse_delta --document-limit=200
go run ./cmd/partijgedrag status openbesluitvorming --source=provincie_limburg
```

Provincies and waterschappen share one set of themes per kind (migration `0013`), assigned after each sync from the motion title and text. After changing keywords, run `maintenance categorize --jurisdiction=nl-provincie-limburg --recategorize`. Geborgde zetels in a waterschap are kept out of the stemwijzer: they are appointed, not elected.

## Deployment

The GitHub CI workflow builds a single container image; running it with `serve` (the default command) is all a server needs. On startup the server applies pending migrations and starts a built-in sync scheduler, so the data stays fresh without an external cron:

- `SYNC_INTERVAL` (default `1h`): how often `serve` runs a full `sync tweedekamer`. The first run starts one minute after boot. Set to `0` to disable, e.g. when scheduling sync externally instead (`deploy/systemd/` has a timer unit for that setup).
- `OPENBESLUITVORMING_SOURCES` (default empty): councils to sync after each Tweede Kamer sync, e.g. `utrecht,nijmegen`. Each run fetches new motions and votes, then up to `SYNC_MOTION_DOCUMENT_LIMIT` motion texts per council at about one per second. A new council's backlog (about 2,500 texts for Utrecht) is worked off over several runs; to load it in one go, run `sync openbesluitvorming --source=KEY --document-limit=10000` once beforehand.
- `SYNC_MOTION_VOTE_LIMIT` (default `250`) and `SYNC_MOTION_DOCUMENT_LIMIT` (default `500`): how many motions get votes/documents backfilled per run. Pipeline advisory locks make concurrent syncs safe: an overlapping run fails fast.
- `SYNC_MOTION_VOTE_UNSETTLED_GRACE` (default `4320h`): re-polls votes for motions with no terminating decision, until this long after they were proposed. A motion is normally ingested before it is voted on, so without this it keeps the zero votes it had on first sight. Nearly all motions are decided within a month; past the window a motion counts as never getting a vote, which keeps the thousands of old undecided motions out of the polling set. Set to `0` to disable.
- `SYNC_MOTION_VOTE_RESYNC_GRACE` (default `720h`): re-polls votes for decided motions until this long after that decision, to pick up late amendments; a `vergissing` is usually filed about a week after the vote. Set to `0` to disable.
- `SYNC_MOTION_DOCUMENT_RESYNC_GRACE` (default `2160h`): retries motions that still have no bullet points, until this long after they were proposed. A published document never changes, so a successful extraction is never fetched again. Past the window a motion counts as permanently without a document, which bounds the retry set. Set to `0` to disable.

## Acknowledgements

This project uses open data provided by the Tweede Kamer der Staten-Generaal (Dutch House of Representatives). For more information about the data sources and API documentation, visit https://opendata.tweedekamer.nl.

