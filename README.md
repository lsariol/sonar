# Sonar

Spark's read-only monitoring service: it measures the server and every container on it, checks the public sites from outside, keeps the history in Postgres, and serves it to authenticated consumers such as the status page on [mobasity.com](https://mobasity.com/status).

Sonar observes and reports. It never starts, stops or changes anything; deploys are [Lighthouse](https://github.com/lsariol/lighthouse)'s job.

## Features

- Each project's state (operational, degraded, down, updating), worked out from its containers, their healthchecks and an outside check of its public address, with daily uptime kept for 380 days.
- Deploys recognised from the container list alone, with the versions before and after and whether the new version came up.
- The host's CPU, memory, swap, load, disk and network traffic, and each service's CPU, memory, network and disk I/O, minute by minute for 30 days.
- Spark's own conditions, such as a full disk, heavy swap or an infrastructure project down, each with since when.
- Each database's connections and size, and each project's data folder, image and volume sizes.
- Each service's public address, the other hostnames it answers on, and whether its traffic counts as audience, from its labels, for an analytics service.
- A public projection for the status page, and owner detail for a private dashboard and the analytics service, each behind its own token.
- A CLI in the API container: `docker exec -it sonar-api /sonar shell`, then `help`.

## Parts

One Go binary, run as three containers:

| Container | Does |
|---|---|
| `sonar-proxy` | The only part with the Docker socket and the projects' data folders. No network; answers four fixed read requests from the agent |
| `sonar-agent` | Samples the host, containers and databases, checks public addresses, writes the history to Postgres |
| `sonar-api` | Serves the data to authenticated consumers on `sonar-api:2500` (the `spark` network) |

## Requirements

- Go 1.27.5
- Docker Desktop, for the containers and the test stage
- Postgres 16, set up with [scripts/db/setup.sql](scripts/db/setup.sql)

## Getting started

1. Create the Docker network the containers join, if it doesn't exist: `docker network create spark`.
2. Create the database and its roles: run `scripts/db/setup.sql` with `psql` as a superuser, giving a password for each login role. It's safe to run again, and never changes the password of a role that exists.

   ```bash
   psql -U postgres -d postgres -v migrator_password=... -v app_password=... \
     -v reader_password=... -v monitor_password=... -f scripts/db/setup.sql
   ```

3. Copy `.env.example` to `.env` and fill it in: the four connection strings, as the containers reach Postgres, and a token of at least 32 random characters for each API consumer (`openssl rand -hex 32`).
4. Start it:

   ```bash
   docker compose -f docker-compose.yml -f docker-compose.dev.yml up --build
   ```

`docker-compose.dev.yml` publishes the API on `127.0.0.1:2501` and keeps what Sonar writes in `.dev/`. All three containers turn `healthy` in `docker ps`, and this returns your local projects:

```bash
curl -H "Authorization: Bearer <dev token>" http://127.0.0.1:2501/v1/status
```

## Configuration

Secrets are read from the environment; every other setting is in the code.

| Variable | Read by | Meaning |
|---|---|---|
| `APP_ENV` | all | `prod` (the default) or `dev` |
| `SONAR_VERSION` | all | The version Sonar reports; `dev` when unset |
| `SONAR_DATABASE_URL` | agent | Postgres as `sonar_app`, which writes the history |
| `SONAR_DATABASE_MIGRATOR_URL` | agent | Postgres as `sonar_migrator`, which runs the migrations at startup |
| `SONAR_DATABASE_MONITOR_URL` | agent | Postgres as `sonar_monitor` (`pg_read_all_stats`), which reads every database's connections and size |
| `SONAR_DATABASE_READER_URL` | api | Postgres as `sonar_reader`, which reads the history |
| `SHARED_SONAR_<CONSUMER>_TOKEN` | api | One bearer token per consumer, 32 characters or more (`internal/api/consumers.go`) |

Labels Sonar reads on other projects' containers:

| Label | Meaning |
|---|---|
| `com.mobasity.public-url` | The service's public address, which Sonar checks from outside every 30 seconds |
| `com.mobasity.check-path` | A path to check instead of the public address's own, such as `/healthz` for a site behind a sign-in |
| `com.mobasity.version` | The version the container runs |
| `com.mobasity.group` | `infrastructure` for a project Spark itself depends on (one that's down is one of Spark's conditions), or `app` |
| `com.mobasity.host-aliases` | Other hostnames the service answers on, comma-separated, such as `www.plop.mobasity.com`: bare public hostnames, at most 20. Sonar lists them but doesn't check them from outside |
| `com.mobasity.analytics` | `audience` (the default) when visitors' traffic to the service counts, or `operational-only` for one whose traffic is only operational, such as a private dashboard |

Sonar passes on only these labels. It reads each service's from its newest running container, and lists a value it refuses, with the reason, in `sonar status` and `/v1/monitor/conditions`.

Host access, in `docker-compose.yml`:

| Container | Mount or capability | Why |
|---|---|---|
| `sonar-proxy` | `/var/run/docker.sock` | The container list, stats and Docker's disk use |
| `sonar-proxy` | `/srv/server/storage` (read-only) and `CAP_DAC_READ_SEARCH` | Sizing each project's data folder; the capability reads and lists files, it never writes |
| `sonar-agent` | `/proc/1/net/dev` (read-only, that one file) | The host's network counters; a container's own `/proc/net` shows only its network |

## API

Every `/v1/` request needs `Authorization: Bearer <token>`. Each consumer's scopes are set in `internal/api/consumers.go`. Times are UTC, percentages are 0 to 100, and anything unknown is `null`.

| Endpoint | Scope | Answers |
|---|---|---|
| `GET /healthz` | none | Whether the API can reach its database, and its version |
| `GET /v1/status?days=90` | `status:read` | Each public project's state, version, uptime and daily history |
| `GET /v1/status/history?range=24h` | `status:read` | The host's CPU and memory (average, extremes, and busiest and quietest minute), and the deploys, for a chart |
| `GET /v1/monitor/status?days=90` | `monitor:read` | `/v1/status` with every project |
| `GET /v1/monitor/projects` | `monitor:read` | Every project now: its group, since when it's in its state, its services (with their public URL, host aliases and analytics label), containers and checks |
| `GET /v1/monitor/conditions` | `monitor:read` | Spark's own conditions and each collector's state; answers without the database |
| `GET /v1/monitor/states?range=7d` | `monitor:read` | Each project's state changes, with the services and checks that weren't up, and where a slow check's time went |
| `GET /v1/monitor/host?range=24h` | `monitor:read` | The host now and over time: CPU, memory, swap, load, disk, network |
| `GET /v1/monitor/usage?range=24h&project=` | `monitor:read` | Each service's CPU, memory, network and disk I/O over time |
| `GET /v1/monitor/databases?range=24h` | `monitor:read` | Each database's connections and size |
| `GET /v1/monitor/disk?range=30d` | `monitor:read` | Each project's data folder, images, containers and volumes on disk |

Chart ranges are `1h`, `24h`, `7d` and `30d`; disk takes `7d`, `30d`, `90d` and `380d`.

## Development

```bash
go test -race ./...                                        # the tests
docker build --target test .                               # gofmt, vet and the tests, as before a deploy
scripts/test-db.sh up && eval "$(scripts/test-db.sh env)"  # a throwaway Postgres: the database tests run too
scripts/test-db.sh down                                    # remove it
```

## Deployment

`docker-compose.yml` is written for [Lighthouse](https://github.com/lsariol/lighthouse), which deploys each version tag. It expects an external Docker network named `spark` and reads its secrets from the environment. Changes are listed in [CHANGELOG.md](CHANGELOG.md).

## License

See [LICENSE](LICENSE).
