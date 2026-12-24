# Changelog

## 0.1.0 (24 December 2026)

First version.

- Checks every ELF program and shared library in every Linux platform of an image in a registry.
- Counts files with execute permission, and mentions other foreign files. `--all` counts those too.
- Applies deletions, replacements and links of later layers, so only files that are left count.
- Recognises macOS programs in Linux images.
- Reports an index and an image configuration that name different platforms.
- Reads layers without compression and with gzip or zstd.
- `--platform`, `--ignore`, `--all`, `--json`, `--max-download` and `--timeout`. Exit codes 0, 1 and 2.
