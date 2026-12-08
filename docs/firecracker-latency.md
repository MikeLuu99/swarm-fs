# Firecracker, gVisor, and Bubblewrap latency

December 6, 2026. All three paths ran on the same ARM64 Linux VM with nested
KVM on an Apple M4. The Firecracker prototype booted a guest and connected
over vsock to the existing gVisor-backed SSH/SFTP gateway, which enforced
RBAC. The two baselines connected directly to the gateway over TCP loopback.

## Neon and R2

Times are median / maximum in milliseconds. Each operation used two warmups
and 12 measured samples. At this sample size, nearest-rank p95 equals the
maximum.

| Operation | Bubblewrap | gVisor | Firecracker + gVisor gateway |
| --- | ---: | ---: | ---: |
| Fresh start through first authorized 4 KiB read | 2,837.43 / 3,330.01 | 3,876.90 / 4,533.73 | 4,145.60 / 4,550.06 |
| Read 4 KiB on an open session | 49.60 / 63.32 | 51.49 / 97.85 | 53.17 / 61.57 |
| Write 4 KiB on an open session | 1,051.48 / 2,228.72 | 1,067.31 / 1,206.81 | 1,066.33 / 1,267.00 |
| Stat on an open session | 0.26 / 0.52 | 0.44 / 1.11 | 0.86 / 1.29 |
| Fresh SSH/SFTP session, then close | 2,517.24 / 2,798.33 | 3,763.22 / 4,850.42 | — |
| Firecracker boot to guest readiness | — | — | 167.81 / 255.29 |
| Firecracker boot, first read, and shutdown | — | — | 4,153.47 / 4,558.71 |

On Neon/R2, the median first read took 269 ms longer through Firecracker
than through gVisor alone. The median interval from guest readiness to the
completed read was 3.96 s. That interval includes the vsock connection,
SSH authentication, gVisor worker startup, and the file read. On open
sessions, median reads ranged from 50 to 53 ms and writes took about 1.07 s.

## Local SQLite and file storage

Times are median / p95 in milliseconds. Each operation used three warmups
and 30 measured samples. The disposable JuiceFS volume used SQLite metadata
and local file objects on tmpfs.

| Operation | Bubblewrap | gVisor | Firecracker + gVisor gateway |
| --- | ---: | ---: | ---: |
| Fresh start through first authorized 4 KiB read | 18.02 / 19.62 | 32.81 / 37.03 | 185.39 / 209.99 |
| Read 4 KiB on an open session | 1.36 / 1.67 | 2.15 / 2.75 | 6.37 / 7.31 |
| Write 4 KiB on an open session | 1.06 / 1.26 | 1.61 / 1.79 | 2.99 / 3.55 |
| Stat on an open session | 0.13 / 0.22 | 0.24 / 0.40 | 0.71 / 1.12 |
| Fresh SSH/SFTP session, then close | 10.65 / 20.29 | 29.39 / 33.91 | — |
| Standalone worker preparation, execution, and cleanup | 16.89 / 18.26 | 28.13 / 35.56 | — |
| Firecracker boot to guest readiness | — | — | 141.12 / 152.08 |
| Firecracker boot, first read, and shutdown | — | — | 192.98 / 218.11 |

## R2 persistence and RBAC

The Neon/R2 run synced an 8 MiB test file in 3.41 s. A fresh JuiceFS mount
with an empty cache fetched all 8,388,608 bytes from R2 and verified the
SHA-256 checksum in 1.05 s. A repeat read took 200.60 ms and fetched zero
additional R2 bytes. These are single observations.

The Firecracker guest read back its authorized write. The gateway rejected
its read and write to an existing file outside its role, and the host
verified that file's contents. The test removed its temporary namespace from
the development volume.

## Method

- The outer Alpine Linux VM ran on Apple Virtualization with four vCPUs,
  3 GiB RAM, and nested KVM. Firecracker v1.18.0 used a minimal prebuilt
  initramfs, one vCPU, and 512 MiB RAM per guest. Cold samples booted a new
  guest each time.
- JuiceFS and the gateway were running before measurement. First-read timing
  starts when the baseline client opens a fresh connection or when the
  Firecracker process launches. It ends after the byte-verified read and
  file close. Guest readiness is a separate marker after vsock loads.
- Open-session reads include open, read to EOF, and close. Writes include
  create or truncate, write, and close. The Neon/R2 mount used a 64 MiB cache
  with prefetch, readahead, writeback, and open cache disabled. The Linux
  host held the storage credentials. The guests used a test SSH identity
  and a dedicated vsock bridge.
- These sequential measurements used a temporary Go test overlay and the
  working checkout at `2719422a` with existing local edits. They describe
  the prototype's end-to-end file path on nested KVM. Provider latency,
  cache state, and run order can affect comparisons.

## Raw evidence

- Local storage [Bubblewrap](benchmarks/2026-12-06-firecracker-local-arm64/bubblewrap.json), [gVisor](benchmarks/2026-12-06-firecracker-local-arm64/gvisor.json), [Firecracker](benchmarks/2026-12-06-firecracker-local-arm64/firecracker.json), and [environment](benchmarks/2026-12-06-firecracker-local-arm64/environment.json).
- Neon/R2 [Bubblewrap](benchmarks/2026-12-06-firecracker-neon-r2-arm64/bubblewrap.json), [gVisor](benchmarks/2026-12-06-firecracker-neon-r2-arm64/gvisor.json), [Firecracker](benchmarks/2026-12-06-firecracker-neon-r2-arm64/firecracker.json), [environment](benchmarks/2026-12-06-firecracker-neon-r2-arm64/environment.json), and [8 MiB persistence](benchmarks/2026-12-06-firecracker-neon-r2-arm64/persistence.json).
