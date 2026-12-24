# platformproof

Your image says `linux/arm64`, but a program inside it is for amd64, so it dies with `exec format error`
on an ARM server.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/wrong-dark.png">
  <img src="docs/images/wrong-light.png" width="594" alt="platformproof quay.io/oauth2-proxy/oauth2-proxy:v7.2.0 prints: linux/amd64 ok, 18 programs. linux/arm64 WRONG, 1 of 18 programs built for something else, amd64 /bin/oauth2-proxy, layer 4 of 5. linux/arm/v6 WRONG, the same program. 2 of 3 checked platforms wrong. The exit code is 1.">
</picture>

Nothing in the image's metadata shows this, and emulation on a developer's computer hides it.
platformproof takes an image name, reads every platform of it straight from the registry and checks every
program file. It needs no Docker, runs nothing from the image and writes nothing to disk.

The picture shows a real release from 2021, checked on 24 December 2026. The project
[was told](https://github.com/oauth2-proxy/oauth2-proxy/issues/1442) at the time; the arm64 image under its
`latest` tag had no wrong programs on the same day.

## Install

You need Go 1.25 or later, on macOS or Linux.

```sh
git clone https://github.com/hellpuffyt/platformproof.git
cd platformproof
go build .
```

## 60-second example

Check one platform of the image in the picture, named by its digest so that it stays the same image. This
downloads 13 MB:

```sh
./platformproof --platform linux/arm64 quay.io/oauth2-proxy/oauth2-proxy:v7.2.0@sha256:21efe7d87bbfde86a2929bc26f5ea2929a3ad263276941bd867b6633c9ca427c
```

Then try your own image. Without `--platform`, every Linux platform is read in full.

Some images carry foreign files on purpose. A file without execute permission is normally not a program that
somebody starts, so it is mentioned but not counted. Here these are test files of the Go source code:

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/clean-dark.png">
  <img src="docs/images/clean-light.png" width="786" alt="platformproof --platform linux/arm64 golang:1-alpine prints: ok, linux/arm64/v8, 29 programs, not counted: 20 foreign files without execute permission, such as libraries. 0 of 1 checked platforms wrong. The exit code is 0.">
</picture>

| Option | Meaning |
|---|---|
| `--platform OS/ARCH[/VARIANT]` | Check only this platform. Can be repeated. |
| `--ignore PATH` | Accept foreign programs at this path or below it, such as `/opt/cross` or `/app/*/prebuilds`. Can be repeated. |
| `--all` | Count foreign files without execute permission too. |
| `--json` | Print JSON, with every finding. |
| `--max-download MB` | Refuse a platform with larger compressed layers. The default is 4096. |
| `--timeout DURATION` | Stop after this long. The default is `30m`. |

| Exit code | Meaning |
|---|---|
| 0 | Every platform was read in full, and no wrong program was found. |
| 1 | Every platform was read in full, and at least one is wrong. |
| 2 | The check could not be completed. This includes a crash, and a finding in one platform when another could not be read. |

Linux and macOS programs are recognised, Windows programs are not: an `.exe` in a Linux image does not
change the result.

For a private registry, set `PLATFORMPROOF_USERNAME` and `PLATFORMPROOF_PASSWORD`. Your Docker login is
not used.

## How it works

1. It asks the registry for the image index and goes through the platforms.
2. It streams the layers from the oldest to the newest and builds a list of files in memory, as a
   container runtime would on disk. Files that a later layer deletes or replaces do not count.
3. Of each file it reads the first 20 bytes. For ELF programs and libraries, they name the processor. A macOS
   program is recognised too, and is always wrong.
4. It compares that with the platform in the index, and the operating system and processor in the index with
   the image's own configuration.

Every download is checked against its SHA-256 digest. Images are treated as hostile: see
[SECURITY.md](SECURITY.md) for the limits.

## What it does not do

- **It does not prove that a program starts.** A missing library, a missing loader or a C library that is
  too old are different problems. [wontexec](https://github.com/GillMacedo/wontexec) looks for those.
- **It cannot tell ARM variants apart.** A program for `arm/v7` in an `arm/v6` image is not found, and
  neither is an amd64 program that needs a newer processor. An index and a configuration that differ only in
  the variant are not reported.
- **It does not check images for other systems.** Windows images are skipped, and so are Windows programs and
  macOS libraries in a Linux image.
- **A wrong library without execute permission does not fail the check** unless you use `--all`. It is
  mentioned. Libraries are loaded without that permission, so a wrong native module of Node.js or Python can
  still break your app.
- **It does not know which programs you use.** A foreign program that is there on purpose is reported
  until you `--ignore` it. 32-bit x86 programs are accepted on amd64. 32-bit ARM programs are reported on
  arm64, because many ARM servers cannot run them, and x32 programs on amd64, because many kernels leave
  x32 out.
- **The image must be in a registry.** To check before you publish, push to a registry on `localhost` first.
- **It downloads whole layers**, so a large image takes as long as a pull. Nothing is kept for next time.
- `go run` turns exit code 2 into 1. Build the program if you use the exit code.

## Comparison with neighbours

Checked on 24 December 2026, from their documentation.

| Tool | What it does | Difference |
|---|---|---|
| [oci-arch-check](https://github.com/erossx/oci-arch-check) | The same check on an image archive on disk | You name the files to check. It works before you push, without a registry. |
| [wontexec](https://github.com/GillMacedo/wontexec) | Checks whether one program of a saved image will start: processor, loader, libraries, user | Much deeper for that one program. It does not look at the others and does not read from a registry. |
| [crane](https://github.com/google/go-containerregistry/tree/main/cmd/crane) with `file` | `crane export --platform` writes one platform's files as an archive, and `file` names the processor of each | The same facts, if you unpack each platform and compare them yourself. |
| [KubeArchInspect](https://github.com/ArmDeveloperEcosystem/kubearchinspect), [dockflight](https://github.com/Faizaanp/dockflight) | Read which platforms an image claims | They do not look at the programs. |

## Tests

```sh
go test ./...
python3 tools/faults.py
```

The tests build images in memory and serve them from a registry on `127.0.0.1`. Random stacks of layers
are also unpacked onto the real disk, and the result must be the same. `tools/faults.py` breaks
one rule of the program at a time, and the tests must fail each time.

On real images: three with a [reported](docs/ENGINEERING_JOURNAL.md#real-images) wrong program were all
found, and 37 others gave no findings. All 37 are small, and only their arm64 side was read. Two of them are
the reason for the execute-permission rule, so they do not count as independent proof of it. Six of the 40 were compared with `crane export`, with the same result.

## Licence

[MIT](LICENSE). The program contains the zstd decoder of
[klauspost/compress](https://github.com/klauspost/compress) (BSD 3-clause, its xxhash part MIT).
