# Security

## Reporting a problem

Use GitHub's private vulnerability reporting: the **Security** tab of this repository, then **Report a
vulnerability**. Please do not open a public issue for it. Only the latest version gets fixes.

What counts: an image or a registry that makes platformproof write a file, run something, use memory
without limit, control your terminal, send your password to the wrong place, or say "ok" about a
platform it did not read in full.

## What to know

- platformproof never runs anything from an image and writes nothing to disk. It keeps the names of the
  files and 20 bytes of each file in memory.
- Every manifest, configuration and layer is checked against its SHA-256 digest.
- It uses HTTPS, except for a registry on this computer (`localhost` or a loopback address).
- A registry can redirect a download to any other HTTPS address, also inside your network. platformproof
  follows it without your login, and accepts only content with the right digest.
- It does not read your Docker login. `PLATFORMPROOF_USERNAME` and `PLATFORMPROOF_PASSWORD` are sent to
  the registry you name, or to the login server that this registry names. That is how the registry
  protocol works, so set them only for a registry you trust.
- Limits for each platform: 4096 MB of compressed layers (`--max-download`), 100 GiB unpacked,
  1,000,000 files, 256 MB of file names and 256 MB of full paths. All findings together may have 16 MB of paths. The whole run stops after 30 minutes (`--timeout`). An image at the file limit can take
  several hundred megabytes of memory.
