# Contributing

A useful bug report has the image name with its digest and the output of platformproof.

You need Go 1.25 or later, and Python 3 for the last command.

```sh
gofmt -l .
go vet ./...
go test ./...
python3 tools/faults.py
```

- The tests use images made in memory and a registry on `127.0.0.1`. Do not add a test that needs the
  internet.
- `tools/faults.py` breaks one rule of the program at a time and expects the tests to fail. A new rule
  needs a new fault.
- Everything in an image is untrusted: names, sizes, links and compressed data. Put a limit on it, and
  print it through `clean`.
- If something cannot be read in full, that is exit code 2. It is never "nothing wrong found", and never
  a finding.
- One dependency, for zstd. A second one needs a very good reason.
