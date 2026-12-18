# Competitor server benchmarks (issue #2141)

Status: **run 2, 2026-12-17**, approved by Nick the same day ("run the benchmarks on the bench
VMs"). B1 (cold start and idle) was run for **Stoat** and **Sharkord**, each against its own
fresh Conch VM. Mumble, Matrix and Backspace were prepared but **not run** for lack of time
(see [Not run](#not-run)). The Fluxer row comes from run 1
([fluxer-competitive-analysis.md](fluxer-competitive-analysis.md#results-run-1)) and was not
re-measured. Nothing here is a capacity figure. All numbers are idle numbers from one shared
host under heavy load from other work.

Raw data, summaries, VM facts and pins:
[stoat-benchmarks/](stoat-benchmarks/) ([pins](stoat-benchmarks/pins.json)) ·
[sharkord-benchmarks/](sharkord-benchmarks/) ([pins](sharkord-benchmarks/pins.json)) ·
[fluxer-benchmarks/](fluxer-benchmarks/) ([pins](fluxer-benchmarks/pins.json)). Scripts:
[competitor-benchmarks/scripts/](competitor-benchmarks/scripts/).

## Method

The method is the #3013 B1 ([Appendix A](fluxer-competitive-analysis.md#appendix-a-benchmark-procedure)
and run 1), with the same scripts generalised from Fluxer to any Docker Compose product.

- **VMs.** For each competitor, two new disposable VMs under libvirt `qemu:///session`:
  `bench3013-conch` and `bench3013-<product>`. Both use the published
  [cloud-init recipe](competitor-benchmarks/scripts/cloud-init-user-data.yaml): 2 vCPU pinned
  to their own host CPUs, 4 GiB, a 40 GB qcow2 overlay over the same verified Ubuntu 24.04
  cloud image (release-20261213), Docker 29.1.3, and the same background services turned off
  ([create-vm.sh](competitor-benchmarks/scripts/create-vm.sh),
  [vm-prep.sh](competitor-benchmarks/scripts/vm-prep.sh)). Each pair was destroyed with its
  disks before the next was made, so at most two VMs ran at once.
- **Conch.** `conchd` from `main` at `7fff976c`, stamped `v0.1.0-bench.2141` and built as
  release.yml builds it (web client embedded). It is installed per [deploy.md](../deploy.md)
  steps 3–7 ([conch-provision.sh](competitor-benchmarks/scripts/conch-provision.sh)): systemd
  unit, its own user, Caddy with `tls internal`, and, for "with voice", LiveKit v1.13.7 with
  TURN off. Variants: without voice (conchd + Caddy) and with voice (+ LiveKit).
- **Competitor.** Each product's own documented self-host path, pinned by tag and image
  digest. A per-product `bench-ctl.sh` (wipe, start, health) does the work, and the product's
  footprint is every container of its Compose project.
- **B1.** This is [b1.py](competitor-benchmarks/scripts/b1.py), the #3013 script with its Conch
  side unchanged. Each repetition wipes the product's data, drops page caches, starts the
  product and polls its health check once a second. It then samples every 10 s for 10 minutes
  (61 samples): cgroup memory, anonymous memory, summed RSS and PSS of the product's processes,
  CPU time, and VM-wide memory in use. There are five repetitions per variant, and the slot
  order is reversed on even repetitions
  ([b1-campaign.sh](competitor-benchmarks/scripts/b1-campaign.sh)). Conch and the competitor
  run at the same time in their own VMs, so both see the same host conditions. A competitor
  with one variant runs beside Conch's "with voice" slot, and its VM sits idle during Conch's
  "without voice" slot. The summariser is the #3013 one
  ([b1-summarize.py](competitor-benchmarks/scripts/b1-summarize.py)): median over repetitions
  of each repetition's median, with min–max. With five repetitions the p95 is the maximum.
- **Host load.** The host's 1-minute load is logged every 10 s and joined to every sample
  (`b1/host-load.csv`, and the `host_load1` columns in `b1-samples.csv` and `b1-runs.csv`).
- **No third-party traffic.** [egress-lock.sh](competitor-benchmarks/scripts/egress-lock.sh)
  was on in every VM, Conch's included, for the whole campaign. It rejects new connections to
  any public address and counts the attempts. Software was downloaded before it was turned
  on. Every LiveKit ran with `use_external_ip: false`, so there was no STUN lookup, and
  Sharkord was given its announced address, so there was no public-IP lookup.

## B1 results

Median over five repetitions (min–max). "Footprint" is what the product's documented install
needs: Conch counts conchd, Caddy and (with voice) LiveKit; each competitor counts every
container its recipe starts. dockerd and containerd are listed separately. Conch without voice
does not need Docker at all, but Docker ran in every VM.

| Product, variant | Run | Time to healthy (s) | Idle RSS (MiB) | Idle PSS (MiB) | cgroup memory incl. page cache (MiB) | Anonymous (MiB) | Idle CPU, % of one core | Whole VM used (MiB) | dockerd + containerd PSS (MiB) |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Conch, no voice (conchd + Caddy) | Stoat run | 0.81 (0.51–3.52) | 73.6 | 73.6 (72.7–75.4) | 87.7 | 17.0 | 0.14 (0.12–0.22) | 415 | 131 |
| Conch, with voice (+ LiveKit) | Stoat run | 2.62 (2.09–28.84) | 122.0 | 122.0 (121.6–123.1) | 143.2 | 31.2 | 0.29 (0.25–0.34) | 446 | 142 |
| **Stoat**, stock recipe (voice always on) | Stoat run | 16.39 (12.22–23.60) | 959.0 | 842.2 (829.4–848.4) | 1,273.1 | 423.1 | 13.36 (12.84–16.14) | 1,346 | 424 |
| Conch, no voice | Sharkord run | 0.48 (0.45–3.49) | 73.6 | 73.6 (73.0–74.2) | 87.7 | 17.2 | 0.11 (0.10–0.14) | 425 | 130 |
| Conch, with voice | Sharkord run | 3.72 (1.59–4.28) | 121.4 | 121.4 (120.6–123.4) | 142.2 | 31.2 | 0.23 (0.19–0.25) | 452 | 141 |
| **Sharkord**, one container (voice built in, no TLS proxy) | Sharkord run | 5.23 (2.22–12.20) | 99.5 | 95.5 (95.0–98.1) | 168.1 | 47.7 | 0.32 (0.25–0.34) | 486 | 165 |
| Conch, no voice | Fluxer run 1 | 0.87 (0.46–7.17) | 74.0 | 74.0 | 88.1 | 17.4 | 0.12 (0.10–0.19) | 420 | 130 |
| Conch, with voice | Fluxer run 1 | 8.76 (8.68–10.42) | 122.7 | 122.7 | 143.7 | 32.2 | 0.24 (0.22–0.32) | 460 | 142 |
| Fluxer, no voice or search | Fluxer run 1 | 12.23 (7.70–172.68) | 607.0 | 454.7 | 653.7 | 242.3 | 2.96 (2.27–3.62) | 769 | 160 |
| Fluxer, defaults (voice and search) | Fluxer run 1 | 12.95 (7.51–15.53) | 698.6 | 540.3 | 754.7 | 274.0 | 3.15 (2.29–3.91) | 802 | 160 |
| Mumble, Matrix (Synapse), Backspace | — | not run | not run | not run | not run | not run | not run | not run | not run |
| TeamSpeak | — | not run: licence not accepted | | | | | | | |
| Discord | — | N/A: SaaS only, no server to run | | | | | | | |

Conch was steady across the three runs: 73.6–74.0 MiB PSS without voice and 121.4–122.7 MiB
with voice, so the fresh Conch VM per run is a usable control.

### Against Conch with voice, in the same run

| Competitor (variant with voice) | PSS | cgroup memory | Idle CPU | Whole VM | Time to healthy |
| --- | --- | --- | --- | --- | --- |
| Stoat | 6.9× | 8.9× | 46× | 3.0× | 6.3× |
| Sharkord | 0.79× | 1.18× | 1.4× | 1.08× | 1.4× |
| Fluxer (run 1) | 4.4× | 5.3× | 13× | 1.7× | 1.5× |

### By component (median PSS; idle CPU, % of one core)

- **Conch:** conchd 27–29 MiB (0.11–0.20 %), Caddy 46–47 MiB, LiveKit 46–47 MiB (0.08 %).
- **Stoat** ([b1-components.csv](stoat-benchmarks/b1/b1-components.csv),
  [b1-component-cpu.csv](stoat-benchmarks/b1/b1-component-cpu.csv)): 15 containers. MongoDB
  198 MiB (6.4 %), MinIO-compatible store 138 MiB, RabbitMQ 109 MiB (6.3 %), web 101 MiB,
  LiveKit 49 MiB, API 50 MiB, Caddy 48 MiB, and eight small Rust services at 9–30 MiB each.
  Almost all of its idle CPU is MongoDB and RabbitMQ, and both run their stock Compose
  healthchecks (`mongosh` and `rabbitmq-diagnostics`) every 10 s. Its dockerd + containerd figure
  (424 MiB, 2.2 %) is about three times the other VMs'. The likely cause, not isolated, is that
  the recipe publishes LiveKit's 101 UDP ports through Docker's port proxy.
- **Sharkord:** one Bun process with mediasoup, 95.6 MiB (0.32 %). It has no TLS edge. Conch's
  Caddy is 46 MiB of its total, so conchd plus LiveKit (75 MiB) is the closer match to
  Sharkord's single process.

### Install size (not a B1 metric; recorded because it was cheap)

These are image and binary sizes as installed in the VMs (`images-*.txt`, `*-vm-facts.txt`).
Conch: the conchd binary is 28.6 MB with the web client inside it, the Caddy package is
49.8 MiB, and the LiveKit image is 136 MB (with voice only). Stoat: 16 images, 4.08 GB as
`docker images` reports them. Sharkord: one image, 985 MB.

### Outbound attempts while idle (egress lock counters)

| VM | Bridged containers | VM itself and host-network containers (IPv4 / IPv6) |
| --- | --- | --- |
| bench3013-stoat (about 2 h) | **3,443** | 734 / 612 |
| bench3013-conch, Stoat run | 0 | 16 / 12 |
| bench3013-sharkord (about 1 h 45 min) | 0 | 149 / 61 |
| bench3013-conch, Sharkord run | 0 | 28 / 21 |

Conch's LiveKit runs on the host network, so it falls in the second column. That column also
includes the guest OS: Ubuntu's NTP client was not turned off, and the attempts in it were not
attributed further. In the Stoat VM, before the lock was first turned on, a 5 s socket watch
([egress-watch.sh](competitor-benchmarks/scripts/egress-watch.sh)) saw the `web` container (whose entrypoint is `npm start`) and the `database` container (the
`mongosh` healthcheck) holding HTTPS connections to public addresses. With the lock on, those
connections were refused. That is the most likely source of the 3,443, but it was not proven
per container. The first, unlocked Stoat campaign was stopped after 12 minutes and discarded
for this reason.

## Caveats

- **Host contention.** The host (16 CPUs) ran other agents throughout. The 1-minute load was
  12.8–96.4 during the Stoat campaign and 7.0–64.4 during the Sharkord campaign, against
  5.4–47.0 in Fluxer run 1. Timings are the noisiest numbers: Conch's "with voice" time to
  healthy was 28.8 s once in the Stoat run, against 2–3 s in its other four repetitions.
  Memory figures varied by under 3 % across repetitions.
- **Versions.** Conch is a stamped build from `main`, not a release, and it is not the build
  used in Fluxer run 1 (`76d302e5`). Stoat is its self-host recipe at `0c740a74` (2026-12-03),
  whose backend is v0.16.5, although v0.16.6 (December security fixes) exists, and whose web
  image is the pre-v0.17 `7e46da7`. Sharkord is v0.0.34, an alpha. Fluxer is
  `fluxer-release@2026.1217.10828`. Exact digests are in each `pins.json`.
- **Not equal shapes.** Stoat has no supported chat-only mode (its Compose recipe always runs
  LiveKit and voice-ingress), and Sharkord's voice is in its one process, so each has a single
  variant, compared with Conch "with voice". Sharkord serves plain HTTP on 4991 as its README
  shows. Conch and Stoat both terminate TLS in Caddy, and Fluxer in its own Caddy.
- **Changes from run 1.** The egress lock and `use_external_ip: false` are new in this run.
  Fluxer run 1 had neither, so its idle numbers may include outbound attempts or STUN that
  these runs blocked. The Conch deploy kit moved to `ops/deploy/` since run 1. Its unit now also
  needs `/var/backups/conch` and the `conch-backup` user (deploy.md step 2), which the
  provision script creates.
- **Names and TLS.** Stoat ran under `stoat.bench.internal`, a name in the VM's `/etc/hosts`.
  Caddy issues `.internal` names from its local authority, so no ACME request was made. With
  a bare IP, Stoat's Caddy refused TLS handshakes that carried no SNI.
- **SQLite against PostgreSQL.** This choice applies to Matrix only, and Matrix was not run.
  The prepared Matrix run measures Synapse on PostgreSQL (recommended for production), with
  and without its MatrixRTC backend, and separately on SQLite.
- **Idle only.** Nobody is connected, so nothing here says how the products behave under load
  (B2–B8 not run).

## Not run

| Case | Product | Reason |
| --- | --- | --- |
| B1 | Mumble 1.5.939 (official `mumble-server` image) | Time. Each B1 campaign takes about 1 h 50 min, and the run was stopped at the coordinator's one-hour limit. The Compose file and health check (Mumble's UDP ping) are written but were never run ([scripts/mumble/](competitor-benchmarks/scripts/mumble/)). |
| B1 | Matrix: Synapse v1.167.1 + PostgreSQL 17, ± MatrixRTC (LiveKit v1.14.1 + lk-jwt-service 0.11.0), and Synapse on SQLite | Time, as for Mumble. The scripts are written but were never run ([scripts/matrix/](competitor-benchmarks/scripts/matrix/)). The run needs three slots per repetition, about 2 h 40 min. |
| B1 | Backspace v1.12.0 | Time, as for Mumble. It has a documented self-host path: a published OCI image and an all-in-one Compose file with Caddy and an optional LiveKit profile. The scripts are written but were never run ([scripts/backspace/](competitor-benchmarks/scripts/backspace/)). |
| B1 | TeamSpeak | Its server needs a licence acceptance that Nick has not given. |
| B1, B9, B10 | Discord | N/A: SaaS only. There is no server to run. |
| B10 (keyring outage) | Stoat, Sharkord, Matrix, Backspace | Time. Each needs its desktop client automated (sign-in, keyring lock and restart) as the Fluxer harness did. Element Desktop (Matrix) is known to keep a key in the OS keyring, so its B10 is the most relevant. |
| B10 | Mumble | N/A by design: the client keeps its certificate in its own database, not in a keyring. |
| B9 (ten servers) | every competitor | Time. It needs ten instances and a desktop harness per product. Stoat's B1 footprint (1.3 GB of the VM in use for one stack) means ten Stoat stacks cannot fit in a 4 GB VM, as with Fluxer. |
| B2–B8, B11, B12 | every product | Outside this run's scope (#3013 Appendix A). |

## Cleanup

Every VM this run made (`bench3013-conch` three times, `bench3013-stoat` and
`bench3013-sharkord`) was destroyed and undefined with `--remove-all-storage`, and its disk
and cloud-init seed were deleted. The `bench3013-disks` storage pool that virt-install made
was destroyed and undefined. Afterwards no `bench3013-*` domain or pool remained. No other VM
was started, stopped or inspected. Synthetic data only: no accounts were made in any product,
and no email, push or third-party service was used.
