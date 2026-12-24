# Engineering journal

## The riskiest question first

Does the answer stay right when later layers delete or replace files? The first test script, before this
project, counted deleted files. So the layer logic was written and tested before anything else.

- `TestLaterLayersDecide`: 29 small cases with hand-written answers: deletions, emptied directories,
  replacements by scripts, links and directories, hard links, and paths through linked directories.
- `TestRandomLayersMatchTheRealFileSystem`: 1500 random stacks of up to 4 layers. Each is also unpacked onto
  the real disk with ordinary file operations, and what is left must be the same. Stacks that a disk
  refuses, such as a file inside a file, are left out: 853 were compared, with 1168 programs left.

Reading the layers from newest to oldest would need less memory, but it cannot work: when a new layer writes
`bin/tool` and `/bin` is a link to `usr/bin`, only an older layer says so.

One choice follows the
[OCI layer specification](https://github.com/opencontainers/image-spec/blob/main/layer.md#whiteouts): a
deletion never hides a file of its own layer, whatever the order in the archive.

## What the survey changed

The first version counted every ELF file. Two ordinary images then failed: `golang:1-alpine`, for 20 test
files of the Go source code, and `ghcr.io/gethomepage/homepage`, for 4 amd64 libraries of a Node.js
package next to the arm64 ones. None of these files has execute permission, so they are not programs that somebody starts. Now they are
mentioned and do not count, unless `--all` is given.

The price: a wrong library without that permission no longer fails the check by itself.

## Real images

All read without a login on 24 December 2026.

Images with a reported fault, all platforms:

| Image | Index digest | Report | Found |
|---|---|---|---|
| `quay.io/oauth2-proxy/oauth2-proxy:v7.2.0` | `sha256:21efe7d87bbfde86a2929bc26f5ea2929a3ad263276941bd867b6633c9ca427c` | [#1442](https://github.com/oauth2-proxy/oauth2-proxy/issues/1442) | arm64 and arm/v6: `/bin/oauth2-proxy` is amd64, 1 of 18 |
| `ghcr.io/inference-sim/blis:v0.24.1` | `sha256:2c049eef9d4d2a108b48e7dedc0ab79c1900f872ae0d37c0ecb5320e79268a81` | [#2949](https://github.com/inference-sim/inference-sim/issues/2949) | arm64: `/usr/local/bin/blis` is amd64, 1 of 20 |
| `ghcr.io/rash-sh/rash:3.1.0` | `sha256:4bd2e7e7d34c9139dfb4d9d1839793289020bb225c5dff3cce29fc5100f75391` | [#2004](https://github.com/rash-sh/rash/issues/2004) | arm64: all 303 programs are amd64, and 383 libraries |

The `latest` arm64 images of the same three projects had no wrong program on the same day.

Images without a known fault, linux/arm64 only, counted the way `--all` does. 44 were chosen for being small and
common, before looking at any result. Of these, 9 were over the limit of 60 MB that was set for this test
and were not read: `node:22-alpine`, `rabbitmq:4-alpine`, `perl:slim`, `composer:2`, `telegraf:alpine`,
`postgres:17-alpine`, `gethomepage/homepage`, `umami` and `esphome`. The homepage image was then read with a
higher limit, and `golang:1-alpine` was added, because foreign files were likely in both.

| Image | arm64 digest | ELF files | Foreign |
|---|---|---|---|
| `alpine:3` | `b5ac4df5e996` | 17 | 0 |
| `busybox:1` | `5516c7597abc` | 421 | 0 |
| `debian:stable-slim` | `62a4fb28fc9b` | 655 | 0 |
| `ubuntu:24.04` | `90aa95dc2dc1` | 723 | 0 |
| `redis:8-alpine` | `7477cffdefe5` | 30 | 0 |
| `nginx:alpine` | `a8fb18930226` | 127 | 0 |
| `traefik:v3` | `f8fd1a477779` | 20 | 0 |
| `caddy:2` | `9ee998103a2b` | 37 | 0 |
| `haproxy:alpine` | `91b9f484761f` | 28 | 0 |
| `httpd:alpine` | `c9b60c287935` | 243 | 0 |
| `memcached:alpine` | `19af553436ab` | 29 | 0 |
| `python:3-alpine` | `2972b0e6b9ba` | 115 | 0 |
| `python:3-slim` | `51cb33aca369` | 746 | 0 |
| `ruby:alpine` | `7038eb703744` | 120 | 0 |
| `php:8-cli-alpine` | `747710b872fa` | 52 | 0 |
| `bash:5` | `14573b3fa7ab` | 59 | 0 |
| `docker:cli` | `3c8d65257dea` | 51 | 0 |
| `eclipse-mosquitto:2` | `5d96ab48dab6` | 53 | 0 |
| `registry:2` | `fa647fc1e5d5` | 20 | 0 |
| `nats:2` | `9c78ea597557` | 1 | 0 |
| `fluent/fluent-bit:latest` | `76b0450c7cf6` | 322 | 0 |
| `quay.io/prometheus/node-exporter:latest` | `d367841185d3` | 413 | 0 |
| `quay.io/prometheus/alertmanager:latest` | `1b56f9349f3d` | 414 | 0 |
| `quay.io/oauth2-proxy/oauth2-proxy:latest` | `694eee97720c` | 1 | 0 |
| `quay.io/coreos/etcd:v3.5.17` | `9daf8fff585b` | 3 | 0 |
| `ghcr.io/astral-sh/uv:latest` | `87b9e2ccf4ce` | 2 | 0 |
| `ghcr.io/rash-sh/rash:latest` | `6470cab3377b` | 686 | 0 |
| `ghcr.io/inference-sim/blis:latest` | `137f0ca1eebd` | 20 | 0 |
| `ghcr.io/dexidp/dex:latest` | `5db161a27647` | 20 | 0 |
| `gcr.io/distroless/static-debian12:latest` | `b6d8cd9eecce` | 0 | 0 |
| `gcr.io/distroless/base-debian12:latest` | `94d5278016c0` | 278 | 0 |
| `gcr.io/distroless/nodejs22-debian12:latest` | `ec255dfa9074` | 282 | 0 |
| `registry.k8s.io/pause:3.10` | `e50b7059b633` | 1 | 0 |
| `registry.k8s.io/coredns/coredns:v1.11.3` | `31440a2bef59` | 1 | 0 |
| `registry.k8s.io/kube-proxy:v1.31.0` | `b7d336a1c5e9` | 202 | 0 |
| `ghcr.io/gethomepage/homepage:latest` | index `4a82cc6e2cd6` | 98 | 4 |
| `golang:1-alpine` | index `8a75a689dd0c` | 49 | 20 |

Which build read what: the 35 images were read by a build that counted every ELF file. The execute-permission rule, the
limit on names and the refusal of unknown entry types came later. The final build then read eight of them again, without findings: alpine, redis,
nginx, debian, httpd, eclipse-mosquitto, dex and kube-proxy.

Without `--all`, none of the 37 has a finding. That is too few, and too small a kind of image, for a
false-alarm rate.

**Compared with another tool.** For six images, the files from `crane export` (go-containerregistry) were read by a separate
script. The number of ELF files and the list of wrong ones were the same: oauth2-proxy v7.2.0 (18, 1 wrong), blis
v0.24.1 (20, 1), rash 3.1.0 (686, 686), `redis:8-alpine` (30, 0), `debian:stable-slim` (655, 0),
`python:3-alpine` (115, 0), all linux/arm64.

## Hostile images

Memory was measured with 999,000 files with names of 200 characters: 311 MB in use, 626 MB taken from the system, on
macOS arm64. Names and link targets are limited to 256 MB in total, because longer names would take more.

## First review

Every point was reproduced before it was changed.

- **Memory.** 39 chained links gave a path of 149 KB out of short names, and every further hard link at its end,
  about 10 bytes in the archive, cost another 149 KB. Full paths are now limited to 256 MB, and those of all
  findings to 16 MB. The search for programs also stops when the time is up.
- **A platform that was not read.** An index entry without an operating system, or with `Linux`, was skipped with
  exit code 0. Now the image itself is asked, or the exit code is 2. Only known other systems and
  `unknown/unknown` are skipped.
- **macOS programs** in a Linux image were "ok" and are now wrong. Windows files are still not recognised: .NET
  images for Linux are full of libraries in that format, and telling them apart needs more than 20 bytes.
- **Redirects.** The token went to another port of the same computer, and an address with its signature could
  appear in an error. Neither happens now.

## Test runs

macOS 27 on arm64, Go 1.27.3, 24 December 2026. The race test, after the first review:

```console
$ go test -count=1 -race ./...
ok  	github.com/hellpuffyt/platformproof	6.462s
```

All 46 faults of `tools/faults.py` were caught, each by a named test. The computer was busy, so they ran in four parts
(12, 12, 12 and 10 faults), not in one go.

A second review then found that a macOS library for several processors was reported as a program. The part for the first
processor is now read as well.

What these runs found on the way:

- Two faults were missed at first. Absolute links were only tested where a relative one gives the same result,
  and the download limit only with a single layer. Both now have a test.
- One fault, an endless loop of links, was only noticed because the tests ran out of time. The tool now insists
  on a failed test, and that fault was replaced by one that a test can see.
- The race detector found the test registry, not the program, sharing data without a lock.

Not run yet: Linux, and Go 1.25. For Linux only `go vet` was run, from macOS. CI covers both.
