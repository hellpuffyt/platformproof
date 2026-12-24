"""Breaks the program on purpose, one rule at a time, and fails if the tests do not notice.

Usage: python3 tools/faults.py
"""

import pathlib
import re
import shutil
import subprocess
import sys
import tempfile

FAULTS = [
    # file, original, broken, what the fault means
    ("rootfs.go", "if n.layer < fs.layer && len", "if len", "deletions also remove files of their own layer"),
    ("rootfs.go", 'if base == ".wh..wh..opq" {', "if false {", "an emptied directory keeps its old files"),
    ("rootfs.go", 'strings.HasPrefix(base, ".wh.")', 'strings.HasPrefix(base, ".no.")', "deleted files still count"),
    ("rootfs.go", "\tdir.children[name] = n\n", "\tif dir.children[name] == nil {\n\t\tdir.children[name] = n\n\t}\n",
     "the first version of a file wins"),
    ("rootfs.go", "\t\t\t\tat = at[:1]\n", "", "absolute links are followed as relative ones"),
    ("rootfs.go", "case symlink:\n\t\t\tif links++", "case kind(99):\n\t\t\tif links++", "linked directories are not followed"),
    ("rootfs.go", 'return nil, fmt.Errorf("too many symbolic links in %q", p)', "return fs.root, nil", "a loop of links passes"),
    ("rootfs.go", "fs.nodes > maxNodes", "false", "no limit on the number of files"),
    ("rootfs.go", "fs.names > maxNames", "false", "no limit on the memory for names"),
    ("rootfs.go", "len(at) > maxDepth", "false", "no limit on depth"),
    ("rootfs.go", "len(h.Name) > maxPath || ", "", "no limit on path length"),
    ("rootfs.go", "t != 2 && t != 3", "t != 2", "position-independent programs and libraries are missed"),
    ("rootfs.go", "t != 2 && t != 3", "t > 4", "object files count as programs"),
    ("rootfs.go", "{183, 64, true}: \"arm64\"", "{62, 64, false}: \"arm64\"", "arm64 is not recognised"),
    ("rootfs.go", 'return fmt.Errorf("%q has the unknown', '_ = fmt.Errorf("%q has the unknown', "unknown entries are passed over"),
    ("rootfs.go", "*n = *dir.children[linkBase]", "n.kind = file", "hard links are missed"),
    ("rootfs.go", "fs.built > maxNames", "false", "no limit on the length of built paths"),
    ("rootfs.go", "if err := ctx.Err(); err != nil", "if err := ctx.Err(); false", "the search for programs ignores the timeout"),
    ("rootfs.go", "if isMacProgram(h)", "if false && isMacProgram(h)", "macOS programs are missed"),
    ("rootfs.go", "io.CopyN(io.Discard, content, at-int64(len(header)))", "io.CopyN(io.Discard, content, 0)",
     "macOS programs for several processors are missed"),
    ("rootfs.go", "binary.LittleEndian.Uint32(h[12:]) == 2 // MH", "true // MH", "macOS libraries count as programs"),
    ("registry.go", 'next.Header.Del("Authorization")', "_ = next", "a redirect passes the token to another port"),
    ("registry.go", "!errors.As(err, &failed)", "!errors.As(err, &failed) || true", "storage signatures appear in errors"),
    ("registry.go", "[]byte{0x1f, 0x8b}", "[]byte{0x1f, 0x8c}", "gzip is not recognised"),
    ("registry.go", "0x28, 0xb5, 0x2f, 0xfd", "0x28, 0xb5, 0x2f, 0xfe", "zstd is not recognised"),
    ("registry.go", 'if err == nil && "sha256:"', 'if false && "sha256:"', "a changed layer is accepted"),
    ("registry.go", 'if want != "" && digest != want', "if false", "a changed manifest is accepted"),
    ("registry.go", "c.left <= 0", "false", "no limit on unpacked data"),
    ("registry.go", "len(b) > maxJSON", "false", "no limit on the size of a manifest"),
    ("registry.go", "\t\terr = unpackErr\n", "\t\t_ = unpackErr\n", "a damaged archive passes"),
    ("registry.go", "IsLoopback()", "IsPrivate()", "plain HTTP is used beyond this computer"),
    ("main.go", "exitFound = 1", "exitFound = 2", "a finding looks like a crash"),
    ("main.go", "\t\t\tcode = exitError\n", "\t\t\tcode = max(code, exitFound)\n", "an incomplete check looks like a finding"),
    ("main.go", "\t\t\tp.Wrong = append(p.Wrong, finding{f.path, f.arch, f.layer})\n", "", "nothing is reported"),
    ("main.go", "f.runnable || o.all", "true", "libraries without execute permission count as programs"),
    ("rootfs.go", "h.Mode&0o111", "h.Mode&0o001", "programs that only their owner can start are missed"),
    ("main.go", ' && d.Platform.OS != "" && d.Platform.Architecture != ""', "", "a platform without a full name is not read from the image"),
    ("main.go", 'return fmt.Errorf("unknown operating system %q", os)', "_ = os", "an unknown operating system is skipped"),
    ("main.go", "*o.reported > maxReported", "false", "no limit on the length of all findings"),
    ("main.go", ' || want == "amd64" && f.arch == "386"', "", "32-bit x86 programs count as wrong"),
    ("main.go", "config.OS != part[0] || config.Architecture != want", "false", "a contradicting image configuration passes"),
    ("main.go", "!unicode.IsPrint(c)", "unicode.IsPrint(-c)", "control characters reach the terminal"),
    ("main.go", "case c < 0x7f:", "case true:", "control characters reach the terminal in JSON"),
    ("main.go", "!o.matched[asked]", "false", "a platform that was asked for and is missing passes"),
    ("main.go", "if checked == 0 {", "if false {", "an image where nothing was checked passes"),
    ("main.go", "size > o.maxDownload", "false", "no limit on the download"),
    ("main.go", "io.WriteString(stdout, text); err != nil", "io.WriteString(stdout, text); false", "lost output looks like a result"),
]

root = pathlib.Path(__file__).resolve().parent.parent
missed = 0
with tempfile.TemporaryDirectory() as tmp:
    copy = pathlib.Path(tmp, "copy")
    shutil.copytree(root, copy, ignore=shutil.ignore_patterns(".git", "docs"))
    for file, original, broken, meaning in FAULTS:
        path = copy / file
        source = path.read_text()
        if source.count(original) != 1:
            sys.exit(f"{file}: {original!r} must occur exactly once")
        path.write_text(source.replace(original, broken))
        build = subprocess.run(["go", "build", "-o", tmp + "/broken", "."], cwd=copy, capture_output=True, text=True)
        test = subprocess.run(["go", "test", "-vet=off", "-timeout=120s", "."], cwd=copy, capture_output=True)
        path.write_text(source)
        if build.returncode:
            sys.exit(f"{meaning}: this fault does not compile\n{build.stderr}")
        # A failed test has to say so: a slow computer or a broken toolchain must not count as "caught".
        failed = re.findall(r"^--- FAIL: (\w+)", test.stdout.decode(errors="replace"), re.M)
        if test.returncode and not failed:
            sys.exit(f"{meaning}: no test failed, but go test did\n{test.stdout.decode(errors='replace')[-2000:]}")
        missed += not failed
        print(f"caught  {meaning} ({failed[0]})" if failed else f"MISSED  {meaning}", flush=True)
print(f"{len(FAULTS) - missed} of {len(FAULTS)} faults caught")
sys.exit(missed > 0)
