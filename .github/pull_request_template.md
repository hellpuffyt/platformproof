## What changes and why

## How you checked it

- [ ] `gofmt -l .` prints nothing, `go vet ./...` and `go test ./...` pass
- [ ] A change to what is reported has a test, and `python3 tools/faults.py` still catches every fault
