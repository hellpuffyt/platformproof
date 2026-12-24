package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// elf makes the first bytes of a little-endian 64-bit ELF file.
func elf(machine, kind uint16) string {
	b := make([]byte, 64)
	copy(b, "\x7fELF\x02\x01\x01")
	binary.LittleEndian.PutUint16(b[16:], kind)
	binary.LittleEndian.PutUint16(b[18:], machine)
	return string(b)
}

var (
	amd64 = elf(62, 2)
	arm64 = elf(183, 3)
)

func reg(name, body string) entry { return entry{tar.Header{Name: name, Typeflag: tar.TypeReg}, body} }
func dir(name string) entry       { return entry{tar.Header{Name: name, Typeflag: tar.TypeDir}, ""} }
func sym(name, to string) entry {
	return entry{tar.Header{Name: name, Linkname: to, Typeflag: tar.TypeSymlink}, ""}
}
func hard(name, to string) entry {
	return entry{tar.Header{Name: name, Linkname: to, Typeflag: tar.TypeLink}, ""}
}

type entry struct {
	tar.Header
	body string
}

func tarball(t testing.TB, entries ...entry) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, e := range entries {
		h := e.Header
		if h.Size = int64(len(e.body)); h.Mode == 0 {
			h.Mode = 0o755
		}
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func unpack(t testing.TB, layers ...[]entry) ([]string, error) {
	t.Helper()
	r := newRootfs()
	for _, l := range layers {
		if err := r.apply(bytes.NewReader(tarball(t, l...))); err != nil {
			return nil, err
		}
	}
	got := []string{}
	list, err := r.programs(t.Context())
	if err != nil {
		return nil, err
	}
	for _, p := range list {
		got = append(got, fmt.Sprintf("%s %s %d", p.path, p.arch, p.layer))
	}
	return got, nil
}

func TestLaterLayersDecide(t *testing.T) {
	l := func(e ...entry) []entry { return e }
	for name, c := range map[string]struct {
		layers [][]entry
		want   []string
	}{
		"kept":                          {[][]entry{l(reg("bin/a", amd64)), l(reg("bin/b", arm64))}, []string{"/bin/a amd64 1", "/bin/b arm64 2"}},
		"deleted":                       {[][]entry{l(reg("bin/a", amd64)), l(reg("bin/.wh.a", ""))}, nil},
		"directory deleted":             {[][]entry{l(reg("opt/x/a", amd64)), l(reg(".wh.opt", ""))}, nil},
		"replaced by the right one":     {[][]entry{l(reg("bin/a", amd64)), l(reg("bin/a", arm64))}, []string{"/bin/a arm64 2"}},
		"replaced by the wrong one":     {[][]entry{l(reg("bin/a", arm64)), l(reg("bin/a", amd64))}, []string{"/bin/a amd64 2"}},
		"replaced by a script":          {[][]entry{l(reg("bin/a", amd64)), l(reg("bin/a", "#!/bin/sh\necho hello, a long line"))}, nil},
		"replaced by an empty file":     {[][]entry{l(reg("bin/a", amd64)), l(reg("bin/a", ""))}, nil},
		"replaced by a symlink":         {[][]entry{l(reg("bin/a", amd64)), l(sym("bin/a", "b"))}, nil},
		"replaced by a directory":       {[][]entry{l(reg("bin/a", amd64)), l(dir("bin/a"))}, nil},
		"directory replaced by a file":  {[][]entry{l(reg("opt/a", amd64)), l(reg("opt", "text"))}, nil},
		"directory repeated":            {[][]entry{l(reg("opt/a", amd64)), l(dir("opt/"))}, []string{"/opt/a amd64 1"}},
		"directory emptied":             {[][]entry{l(reg("opt/a", amd64)), l(dir("opt/"), reg("opt/.wh..wh..opq", ""), reg("opt/b", arm64))}, []string{"/opt/b arm64 2"}},
		"emptied after new file":        {[][]entry{l(reg("opt/a", amd64)), l(reg("opt/b", arm64), reg("opt/.wh..wh..opq", ""))}, []string{"/opt/b arm64 2"}},
		"deleted and added, one layer":  {[][]entry{l(reg("bin/a", amd64)), l(reg("bin/a", arm64), reg("bin/.wh.a", ""))}, []string{"/bin/a arm64 2"}},
		"deleted, added again later":    {[][]entry{l(reg("bin/a", amd64)), l(reg("bin/.wh.a", "")), l(reg("bin/a", amd64))}, []string{"/bin/a amd64 3"}},
		"twice in one layer":            {[][]entry{l(reg("bin/a", amd64), reg("bin/a", arm64))}, []string{"/bin/a arm64 1"}},
		"hard link outlives the file":   {[][]entry{l(reg("bin/a", amd64), hard("bin/b", "bin/a")), l(reg("bin/.wh.a", ""))}, []string{"/bin/b amd64 1"}},
		"hard link to a lower layer":    {[][]entry{l(reg("bin/a", amd64)), l(hard("bin/b", "bin/a"))}, []string{"/bin/a amd64 1", "/bin/b amd64 2"}},
		"through a linked directory":    {[][]entry{l(sym("bin", "usr/bin"), reg("usr/bin/a", amd64)), l(reg("bin/a", arm64))}, []string{"/usr/bin/a arm64 2"}},
		"through an absolute link":      {[][]entry{l(sym("bin", "/usr/bin"), reg("usr/bin/a", amd64)), l(reg("bin/a", arm64))}, []string{"/usr/bin/a arm64 2"}},
		"absolute link further down":    {[][]entry{l(sym("opt/bin", "/usr/bin"), reg("usr/bin/a", amd64)), l(reg("opt/bin/a", arm64))}, []string{"/usr/bin/a arm64 2"}},
		"relative link further down":    {[][]entry{l(sym("opt/bin", "../usr/bin"), reg("usr/bin/a", amd64)), l(reg("opt/bin/a", arm64))}, []string{"/usr/bin/a arm64 2"}},
		"deleted through a linked dir":  {[][]entry{l(sym("bin", "usr/bin"), reg("usr/bin/a", amd64)), l(reg("bin/.wh.a", ""))}, nil},
		"linked directory replaced":     {[][]entry{l(sym("bin", "usr/bin"), reg("usr/bin/a", amd64)), l(dir("bin"), reg("bin/a", arm64))}, []string{"/bin/a arm64 2", "/usr/bin/a amd64 1"}},
		"dot-dot stops at the root":     {[][]entry{l(reg("../../bin/a", amd64)), l(reg("/bin/a", arm64))}, []string{"/bin/a arm64 2"}},
		"link stops at the root":        {[][]entry{l(sym("up", "../../.."), reg("up/bin/a", amd64)), l(reg("./bin/a", arm64))}, []string{"/bin/a arm64 2"}},
		"odd deletions do nothing":      {[][]entry{l(reg("bin/a", amd64)), l(reg("bin/.wh.", ""), reg("bin/.wh...", ""), reg("no/.wh.a", ""), reg("bin/a/.wh.b", ""))}, []string{"/bin/a amd64 1"}},
		"devices replace files":         {[][]entry{l(reg("a", amd64)), l(entry{tar.Header{Name: "a", Typeflag: tar.TypeFifo}, ""})}, nil},
		"object files are not programs": {[][]entry{l(reg("lib/m.ko", elf(62, 1)), reg("core", elf(62, 4)))}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := unpack(t, c.layers...)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(got, "\n") != strings.Join(c.want, "\n") {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// A chain of links makes long paths out of short names, once more for every file at its end.
func TestLongPathsAreCounted(t *testing.T) {
	part := strings.Repeat(strings.Repeat("d", 200)+"/", 19)
	layer := []entry{reg("elf", amd64), sym("s0", part)}
	for i := 1; i < 10; i++ {
		layer = append(layer, sym(fmt.Sprint("s", i), fmt.Sprint("s", i-1, "/", part)))
	}
	for i := range 10 {
		layer = append(layer, hard(fmt.Sprint("s9/", i), "elf"))
	}
	r := newRootfs()
	if err := r.apply(bytes.NewReader(tarball(t, layer...))); err != nil {
		t.Fatal(err)
	}
	list, err := r.programs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	long := 0
	for _, p := range list {
		long += len(p.path)
	}
	if long < 5*r.names || r.built < long { // otherwise this tests nothing, or the paths are not counted
		t.Errorf("%d bytes of names, %d of paths, %d counted", r.names, long, r.built)
	}

	r.built = maxNames - long/2
	if _, err := r.programs(t.Context()); err == nil {
		t.Error("no limit on the length of all paths")
	}
	r.built = 0
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.programs(ctx); err == nil {
		t.Error("the search does not stop when the time is up")
	}
}

// The operating system is the judge: unpack random layers onto a real disk and compare what is left.
func TestRandomLayersMatchTheRealFileSystem(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	names := []string{"a", "b", "c"}
	randomPath := func() string {
		p := names[rnd.Intn(3)]
		for rnd.Intn(2) == 0 {
			p += "/" + names[rnd.Intn(3)]
		}
		return p
	}
	compared, programs := 0, 0
	for i := 0; i < 1500; i++ {
		disk := t.TempDir()
		var layers [][]entry
		ok := true
		for range 1 + rnd.Intn(4) {
			var gone, layer []entry
			for range 1 + rnd.Intn(5) {
				p := randomPath()
				switch rnd.Intn(7) {
				case 0, 1:
					layer = append(layer, reg(p, amd64))
				case 2:
					layer = append(layer, reg(p, arm64))
				case 3:
					layer = append(layer, dir(p))
				case 4:
					layer = append(layer, sym(p, names[rnd.Intn(3)]))
				case 5:
					gone = append(gone, reg(filepath.Join(filepath.Dir(p), ".wh."+filepath.Base(p)), ""))
				case 6:
					gone = append(gone, reg(p+"/.wh..wh..opq", ""))
				}
			}
			// Deletions first: that is the order in which a plain disk gives the specified result.
			layer = append(gone, layer...)
			layers = append(layers, layer)
			for _, e := range layer {
				if !onDisk(disk, e) {
					ok = false // for example a file inside a file, or a loop of links
				}
			}
		}
		got, err := unpack(t, layers...)
		if !ok || err != nil {
			continue
		}
		seen := map[string]string{}
		for _, line := range got {
			f := strings.Fields(line)
			seen[f[0]] = f[1]
		}
		want := map[string]string{}
		err = filepath.WalkDir(disk, func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			b, err := os.ReadFile(p)
			want[strings.TrimPrefix(p, disk)] = map[string]string{amd64: "amd64", arm64: "arm64"}[string(b)]
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(seen, want) {
			t.Fatalf("stack %d: %v\ngot  %v\ndisk %v", i, layers, seen, want)
		}
		compared++
		programs += len(want)
	}
	t.Logf("compared %d stacks with %d programs left", compared, programs)
	if compared < 500 || programs < 500 {
		t.Errorf("too few stacks to mean anything")
	}
}

func onDisk(root string, e entry) bool {
	p := filepath.Join(root, e.Name)
	parent, base := filepath.Split(p)
	if strings.HasPrefix(base, ".wh.") {
		if s, err := os.Stat(parent); err != nil || !s.IsDir() {
			return true
		}
		if base != ".wh..wh..opq" {
			return os.RemoveAll(filepath.Join(parent, base[4:])) == nil
		}
		// ReadDir follows a link in the last place, RemoveAll on parent would not.
		list, _ := os.ReadDir(parent)
		for _, d := range list {
			if os.RemoveAll(filepath.Join(parent, d.Name())) != nil {
				return false
			}
		}
		return true
	}
	if s, err := os.Lstat(p); err == nil && !(s.IsDir() && e.Typeflag == tar.TypeDir) {
		if os.RemoveAll(p) != nil {
			return false
		}
	}
	if os.MkdirAll(parent, 0o755) != nil {
		return false
	}
	switch e.Typeflag {
	case tar.TypeDir:
		return os.MkdirAll(p, 0o755) == nil
	case tar.TypeSymlink:
		return os.Symlink(e.Linkname, p) == nil
	}
	return os.WriteFile(p, []byte(e.body), 0o644) == nil
}
