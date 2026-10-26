# The docker backend

With `-backend docker` (or `MUDFLAPS_BACKEND=docker`) mudflaps runs every
machine as a real container on a Docker Engine. The Machines API in front stays
the same — states, leases, versions, `/wait`, errors — but `exec` runs a real
command, a machine's process can crash, and its files and volumes are real.
mudflaps talks to the Engine's HTTP API directly with the Go standard library;
it needs no Docker SDK and no `docker` CLI.

## Configuration

| Flag | Environment | Default | Meaning |
| --- | --- | --- | --- |
| `-backend docker` | `MUDFLAPS_BACKEND=docker` | `memory` | Select this backend. |
| `-docker-host` | `MUDFLAPS_DOCKER_HOST` | `unix:///var/run/docker.sock` | Engine endpoint: `unix://`, `tcp://` or `http://`. |
| `-docker-prefix` | `MUDFLAPS_DOCKER_PREFIX` | `mudflaps-` | Starts the name of every network, container and volume mudflaps creates. |
| `-docker-namespace` | `MUDFLAPS_DOCKER_NAMESPACE` | `default` | Value of the `mudflaps.namespace` label on everything mudflaps creates. |
| `-docker-platform` | `MUDFLAPS_DOCKER_PLATFORM` | `linux/amd64` | Platform images are pulled and containers created for. |
| `-docker-clean` | `MUDFLAPS_DOCKER_CLEAN=1` | off | Remove the namespace's leftovers at startup instead of refusing to start. |
| `-docker-clean-on-exit` | `MUDFLAPS_DOCKER_CLEAN_ON_EXIT=1` | off | Remove all of the namespace's resources when mudflaps stops. |

mudflaps negotiates the Engine API version (it speaks 1.41 to 1.47) and exits
at once when the daemon does not answer.

## Isolation

Every resource mudflaps creates carries the namespace label, and mudflaps only
ever lists, changes or removes resources with that label: containers, networks
and volumes of other tools, or of another mudflaps with another namespace, are
never touched. To run several instances against one daemon, give each its own
namespace **and** its own prefix (names must not collide either).

The store lives in memory; the containers do not. At startup mudflaps looks for
resources of its namespace left by an earlier run and, by default, **refuses to
start**, listing them. Remove them yourself, or start once with `-docker-clean`
to let mudflaps remove them. Stopping mudflaps leaves its containers, networks
and volumes in place, unless `-docker-clean-on-exit` asks it to remove them
all as it stops — handy when mudflaps runs in Compose and goes through
`down`/`up` cycles.

## What maps to what

| Machines API | Docker |
| --- | --- |
| App | A `bridge` network `<prefix><app>` (not internal: machines reach the Internet). |
| Machine | A container `<prefix><app>-<machine id>` on its app's network, hostname = machine ID. |
| Volume | A local volume `<prefix><app>-<volume id>`. |

A machine's container is built from its config:

- `image` — pulled for the configured platform when not present locally. A
  pull that fails settles the machine in `failed`; so does the
  `mudflaps/unpullable` sentinel, without asking any registry.
- `env`, plus the app's secrets (unless `skip_secrets`), plus `FLY_APP_NAME`,
  `FLY_MACHINE_ID`, `FLY_ALLOC_ID`, `FLY_REGION`, `FLY_PRIVATE_IP`,
  `FLY_IMAGE_REF`, `FLY_MACHINE_VERSION` and `FLY_VM_MEMORY_MB`. Later sources
  win: `FLY_*`, then `env`, then secrets. Secret values are passed when the
  container is (re)created and never written to disk by mudflaps.
- `init.exec` replaces the image's entrypoint and command; otherwise
  `init.entrypoint` and `init.cmd` set them (Docker's rule: overriding the
  entrypoint drops the image's command). `init.tty` allocates a TTY.
- `guest.memory_mb` and `guest.cpus` become memory and CPU limits.
- `mounts` mount the machine's volumes at their paths.
- `files` are copied into the container before it starts: `raw_value` and
  `secret_name` (both base64 content); `image_config` is not supported.
- `stop_config.signal` and `stop_config.timeout` become the container's stop
  signal and timeout, used by stop, restart and update.
- `restart.policy` (`no`, `always`, `on-failure` with `max_retries`) becomes
  Docker's restart policy; without one the container is not restarted.
- Labels name the app, machine, instance and region; network aliases resolve
  the machine as `<id>`, `<id>.vm.<app>.internal`, `<region>.<app>.internal`
  and `<app>.internal` from the app's other containers.

## Lifecycle

| Operation | Docker |
| --- | --- |
| create | Create the container and start it (`skip_launch`: nothing until the first start). |
| start | Start it — creating it first if it has none — or unpause a suspended one. |
| stop | Stop it with its stop signal and timeout. |
| restart | Restart it. |
| suspend | `docker pause`; start resumes it. |
| update | Stop and remove the container, create a new one from the new config on the same volumes, start it. |
| destroy | Remove the container forcibly, then reap the machine. |
| exec | Run the command (argv, or `cmd` split on spaces) and return stdout, stderr and the exit code; `timeout` (default 30s) bounds it; `stdin` is not supported. |
| signal | Send the signal to the main process. |
| ps | `docker top`: PID, RSS and command. |

Operations on one machine run one at a time, in the order they were asked for;
the API answers at once and the machine settles when the container does.

mudflaps follows the daemon's events for its namespace. When a container stops
on its own — its process exited, or it was killed for running out of memory —
and Docker does not restart it, the machine settles in `stopped` (exit code 0)
or `failed` (any other code, or an OOM kill), with an `exit` event. Stops
mudflaps asked for are not mistaken for exits.

A volume's size is a record only (Docker volumes have none), so `extend` changes
the record; deleting a volume removes the Docker volume.

## Running mudflaps in a container

mudflaps needs the daemon's socket. Mount it, and let the image's `nonroot`
user use it by adding the socket's group:

```sh
docker run --rm -p 4280:4280 \
  -v /var/run/docker.sock:/var/run/docker.sock \
  --group-add "$(stat -c %g /var/run/docker.sock)" \
  -e MUDFLAPS_BACKEND=docker \
  -e MUDFLAPS_DOCKER_NAMESPACE=dev \
  mudflaps:local
```

With Compose, put the group in `group_add` (the socket's numeric GID, here read
from `DOCKER_GID` in the environment or an `.env` file):

```yaml
services:
  mudflaps:
    image: mudflaps:local
    ports: ["4280:4280"]
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
    group_add:
      - "${DOCKER_GID}"
    environment:
      MUDFLAPS_BACKEND: docker
      MUDFLAPS_DOCKER_NAMESPACE: dev
```

Without the group, mudflaps exits with `dial unix /var/run/docker.sock:
connect: permission denied`.

!!! warning
    Access to the Docker socket is root-equivalent on the host: whoever can
    talk to mudflaps can run containers there. Bind its port to localhost or a
    private network, and run it only on hosts meant for tests.

## Not modeled yet

- Fly's proxy: no routing by app name, no `autostart`/`autostop` waking or
  stopping machines; ports in `services` are not published.
- The `/.fly/api` socket inside machines.
- Volume snapshots copy no data; `host_status` is not derived from the daemon
  (it stays injectable through `/_mudflaps/`).
- `private_ip` is mudflaps' address in the app's `network_cidr`, not the
  container's Docker address.
- Real Fly runs microVMs; isolation here is a container's.

## Integration tests

The backend's integration tests run against the local daemon, behind a build
tag so that `go test ./...` does not need Docker:

```sh
just test-docker   # go test -tags docker -count=1 -run Integration ./internal/backend/docker/
```

They build their workload image `FROM scratch` from
`internal/backend/docker/testdata/machine` (nothing is pulled), use a
namespace of their own, and fail if any container, network or volume of it is
left at the end.
