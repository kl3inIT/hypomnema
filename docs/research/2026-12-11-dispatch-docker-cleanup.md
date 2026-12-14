# A Dispatch's Docker containers and volumes end with it (2026-12-11)

Issue #2593. On the large node a review worker's ClickHouse container, with bind mounts under its Dispatch's `run/tmp`,
ran 2.5 days after its Dispatch ended and filled the disk; 100 anonymous volumes (9 GB) were also left. A Dispatch's
end cleaned its cgroup scope, worktree and temp, but containers live under `dockerd`, outside the scope.

References cloned into `.tmp/` and read at these revisions: testcontainers/moby-ryuk `e27dab4adb19`,
testcontainers/testcontainers-go `cfbec23328ad`, nektos/act `9ae6f10002ba`, actions/runner `75697f7df6b1`,
coder/coder `b5eea46f5470`, Tecnativa/docker-socket-proxy `8dbf60785172`, moby/moby `9dffb89638cd` (sparse).

## How each finds and removes what a run made

| | Attribution | When it removes | How it removes | Never touches |
|---|---|---|---|---|
| **Testcontainers + Ryuk** | The client library labels each object it creates: `org.testcontainers=true`, `org.testcontainers.sessionId=<session>` (testcontainers-go `internal/core/labels.go:14-44`), and sends Ryuk the label filter (`reaper.go:1104-1115`). | When the session's TCP connection to Ryuk drops and none comes back within `RYUK_RECONNECTION_TIMEOUT` (10s), or none came within `RYUK_CONNECTION_TIMEOUT` (60s) (moby-ryuk `config.go:13-18`, `reaper.go:158-176,302-375`). | Lists containers (`All`), networks, volumes, images by the filters, skipping ones created after the prune began (`reaper.go:378-433,436-480`); removes containers with `RemoveVolumes: true, Force: true`, then networks, then volumes (forced), then images (`reaper.go:30-36,673-700`), retrying (`reaper.go:707-760`). | Anything without the session's labels; the reaper container itself (`reaper.go:456-459`). |
| **nektos/act** | None by label: the job's containers, `<job>` and `<job>-env` volumes and the job network are named by the job and kept as references (`pkg/runner/run_context.go:362-391`). | At "Complete job", in a `Finally`, so after a failure too; on cancel with a fresh context and a 1-minute (stop) / 5-minute (post steps) budget (`pkg/runner/job_executor.go:104-118,136-150`). | `ContainerRemove` with `RemoveVolumes: true, Force: true` (`pkg/container/docker_run.go:334-350`); volumes not forced (`run_context.go:369-370`, `docker_volume.go:12-51`); then the network (`docker_network.go:45-70`). | What it did not name. |
| **actions/runner** | `--label <DockerInstanceLabel>` on every container and network it creates; the label is a hash of the runner's `.runner` file, one per runner (`src/Runner.Worker/Container/DockerCommandManager.cs:44-53,115,199,287-289`). | At job end (a registered post-job step, `ContainerOperationProvider.cs:57-63,144-154`) and at the next job's start: "Clean up resources from previous jobs" (`ContainerOperationProvider.cs:73-90`). | `docker rm --force` of each labeled container (`DockerCommandManager.cs:269-272`), `docker network prune --filter label=…` (`:298-300`). | Other runners' and the host's objects (other label values). |
| **Coder** | Terraform state names each resource of a workspace; templates also label them `coder.workspace_id` etc. "to keep track of orphan resources" (`examples/templates/docker/main.tf:147-171,193-211`). | On a stop (`start_count = 0` drops the container, keeps the home volume) and on delete, a `terraform apply -destroy` (`provisioner/terraform/executor.go:346-349`). | Terraform destroys what its state holds; the volume has `ignore_changes = all` and lives until delete (`main.tf:148-152`). | What is not in the workspace's state. |
| **Tecnativa docker-socket-proxy** | No attribution: an HAProxy in front of the socket that allows or denies requests by method and path, `^(/v[\d\.]+)?/…` (`system_files/usr/local/etc/haproxy/haproxy.cfg.template:39-54`). | – | – | – |
| **moby (the Engine)** | Anonymous volumes carry `com.docker.volume.anonymous` (`daemon/volume/service/service.go:63`). | – | A removal with `v` removes the container's anonymous volumes, never named ones, and ignores "in use" when another container still mounts one (`daemon/mounts.go:51-78`). | Named volumes on `rm -v`. |

What they share: the run's objects carry a label (Ryuk, the runner, Coder's templates) or a name (act) the runner
gave them; removal is containers first, forced, with their anonymous volumes, then networks, then volumes; it happens
at the end of the run whatever its outcome (act's `Finally`, the runner's post-job step, Ryuk on disconnect), and a
leftover from a run that never cleaned up is removed by the next start (the runner).

## What differs here

In every reference the runner itself, or a client library, creates the objects and so labels them. Here the agent
writes its own `docker`, compose or Testcontainers calls. Three ways to label them were weighed:

| Option | Covers | Breaks | From |
|---|---|---|---|
| **A per-Dispatch socket proxy** that adds the labels on create; `DOCKER_HOST` names it | Every client that honours `DOCKER_HOST`: the docker CLI, compose, buildx, Testcontainers (Go and Java read `DOCKER_HOST`, `internal/core/docker_host.go:82-175`) | Nothing measured: Ryuk mounts the socket `DOCKER_HOST` names (`reaper.go:876-891`), and dockerd can mount a socket under the node's home (integration test). A worker that passes `-H` or its own context bypasses it. | Labels: Ryuk, the runner. A proxy in front of the socket: docker-socket-proxy. Adding labels in the proxy: **inference**, no reference does it. |
| A `docker` CLI wrapper | The CLI only | Testcontainers, compose's and any SDK's API calls are not labeled | No reference |
| Bind mounts under the Dispatch's directories plus `docker events` | The incident's container (bind mounts under `run/tmp`) | A container with no bind mount, named volumes, networks; `docker events` gives no caller | No reference |

**Chosen: the proxy**, served by the shim (`internal/node/shim`), not by the daemon: the shim lives exactly as long as
the worker and outlives a daemon restart, so the socket is there whenever the worker runs and gone once it ended
(inference). It also makes a `docker rm` of the Dispatch's own container take its anonymous volumes, as `--rm`, act
and Ryuk do, so a `docker rm` or `compose down` without `-v` leaves none (inference; the Engine keeps one another
container mounts, `daemon/mounts.go:71-78`). Hijacked streams (attach, a non-detached exec, BuildKit's session) are
spliced with a half-close, so `echo x | docker run -i …` still gets its output (integration test); a detached exec is
answered as an ordinary 200 on the same connection, so a create that follows it on the client's pooled connection
still passes the proxy and gets its labels (proxy test).

Removal follows the references: at the worker's end, whatever the outcome (act, the runner's post step), containers
forced with `v`, then networks, then volumes the Dispatch created (Ryuk's order; not forced, as act, so one a stranger
mounts stays). Each cleanup pass, the first after a start included (the runner's "previous jobs" step), removes what
belongs to a Dispatch the node's state does not hold live, and counts what each holds (writable layers via
`size=1`, volumes via `/system/df?type=volume`) in the cleanup record.

The node label (`hypomnema.node=<node home>`) beside the Dispatch's is the runner's per-runner label: two nodes on one
machine share one `dockerd`, and one must not remove what another's live Dispatch made.

Left out: images (Ryuk removes labeled images; a Dispatch's builds are not labeled by the proxy's create rewrite,
and an image another Dispatch pulled may be shared); Ryuk's "created after the prune began" guard (the Dispatch has
ended, its socket is gone); retries inside one removal (the next pass retries); macOS and Windows nodes (Docker
Desktop's VM cannot mount a socket under the node's home).
