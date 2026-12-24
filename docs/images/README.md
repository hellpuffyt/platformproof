# How the pictures were made

`tools/screenshots.py` runs the commands below on real public images and draws what they printed, with
colours added by the script. platformproof itself prints no colours. Made on 24 December 2026.

```sh
go build .
uv run --no-project --with pillow==12.0.0 python tools/screenshots.py
```

It needs [uv](https://docs.astral.sh/uv/) and macOS, because it uses the system font Menlo, and downloads about 115 MB.

| Picture | Command |
|---|---|
| `wrong-*.png` | `platformproof quay.io/oauth2-proxy/oauth2-proxy:v7.2.0` |
| `clean-*.png` | `platformproof --platform linux/arm64 golang:1-alpine` |
| `social-preview.png` | The first command. The three progress lines and the exit code are left out to fit. |

The tag `golang:1-alpine` moves, so its digest and counts will change.
