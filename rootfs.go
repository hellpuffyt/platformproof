package main

import (
	"archive/tar"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
)

// Limits on what one platform of an image may contain. The image is not trusted.
const (
	maxNodes   = 1_000_000 // files and directories, over all layers
	maxNames   = 256 << 20 // bytes in all paths and link targets, which stay in memory
	maxPath    = 4096      // Linux PATH_MAX
	maxDepth   = maxPath / 2
	maxSymlink = 40 // Linux follows at most 40 symbolic links in one path
)

type kind byte

const (
	other kind = iota // device, pipe
	directory
	file
	symlink
)

// node is one entry of the root file system. Of a file only the ELF header is kept.
type node struct {
	kind     kind
	layer    int // the last layer that wrote this entry
	children map[string]*node
	target   string // of a symbolic link
	arch     string // of a program or shared library, otherwise empty
	runnable bool   // somebody has execute permission
}

// rootfs is what a container runtime would see after it unpacked the layers one after another.
type rootfs struct {
	root  *node
	layer int
	nodes int
	names int
	built int // bytes in the paths that programs has put together
}

func newRootfs() *rootfs {
	return &rootfs{root: &node{kind: directory, children: map[string]*node{}}}
}

type program struct {
	path     string
	arch     string
	layer    int
	runnable bool
}

// apply unpacks the next layer. Whiteouts hide what lower layers wrote, never what this layer
// wrote, so the order of the entries does not matter.
func (fs *rootfs) apply(layer io.Reader) error {
	fs.layer++
	tr := tar.NewReader(layer)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		// Paths with ".." or a leading "/" are cut off at the image root below, as runtimes do.
		if err != nil && !errors.Is(err, tar.ErrInsecurePath) {
			return err
		}
		if err := fs.entry(h, tr); err != nil {
			return err
		}
	}
}

func (fs *rootfs) entry(h *tar.Header, content io.Reader) error {
	if len(h.Name) > maxPath || len(h.Linkname) > maxPath {
		return fmt.Errorf("a path is longer than %d bytes", maxPath)
	}
	if fs.names += len(h.Name) + len(h.Linkname); fs.names > maxNames {
		return fmt.Errorf("the paths take more than %d MB", maxNames>>20)
	}
	if h.Typeflag == tar.TypeXGlobalHeader {
		return nil
	}
	parent, base := path.Split(path.Clean("/" + h.Name))
	if base == "" { // the root directory itself
		return nil
	}

	if strings.HasPrefix(base, ".wh.") {
		dir, err := fs.dir(parent, false)
		if err != nil || dir == nil {
			return err
		}
		if base == ".wh..wh..opq" {
			for name := range dir.children {
				fs.removeLower(dir, name)
			}
		} else {
			fs.removeLower(dir, strings.TrimPrefix(base, ".wh."))
		}
		return nil
	}

	n := &node{layer: fs.layer}
	switch h.Typeflag {
	case tar.TypeDir:
		n.kind, n.children = directory, map[string]*node{}
	case tar.TypeSymlink:
		n.kind, n.target = symlink, h.Linkname
	case tar.TypeReg, tar.TypeGNUSparse:
		n.kind, n.runnable = file, h.Mode&0o111 != 0
		var header [20]byte
		if _, err := io.ReadFull(content, header[:]); err == nil {
			if at := firstMacSlice(header); at > 0 {
				// The part for the first processor says whether this is a program or a library.
				if _, err := io.CopyN(io.Discard, content, at-int64(len(header))); err != nil && err != io.EOF {
					return err
				}
				header = [20]byte{}
				if _, err := io.ReadFull(content, header[:]); err != nil && err != io.EOF && !errors.Is(err, io.ErrUnexpectedEOF) {
					return err
				}
			}
			n.arch = programArch(header)
		} else if err != io.EOF && !errors.Is(err, io.ErrUnexpectedEOF) {
			return err
		} else if h.Size >= int64(len(header)) {
			return io.ErrUnexpectedEOF
		}
	case tar.TypeLink:
		linkParent, linkBase := path.Split(path.Clean("/" + h.Linkname))
		dir, err := fs.dir(linkParent, false)
		if err != nil {
			return err
		}
		if dir == nil || dir.children[linkBase] == nil || dir.children[linkBase].kind == directory {
			return fmt.Errorf("hard link %q points to %q, which is not a file in the image", h.Name, h.Linkname)
		}
		*n = *dir.children[linkBase]
		n.layer = fs.layer
	case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
	default: // container runtimes refuse these as well
		return fmt.Errorf("%q has the unknown entry type %q", h.Name, h.Typeflag)
	}

	dir, err := fs.dir(parent, true)
	if err != nil {
		return err
	}
	if old := dir.children[base]; old != nil && old.kind == directory && n.kind == directory {
		old.layer = fs.layer
		return nil
	}
	return fs.set(dir, base, n)
}

func (fs *rootfs) set(dir *node, name string, n *node) error {
	if fs.nodes++; fs.nodes > maxNodes {
		return fmt.Errorf("more than %d files", maxNodes)
	}
	dir.children[name] = n
	return nil
}

// dir finds a directory, following symbolic links and never leaving the image root.
// Missing directories are created, or give nil.
func (fs *rootfs) dir(p string, create bool) (*node, error) {
	at := []*node{fs.root}
	todo := strings.Split(p, "/")
	for links := 0; len(todo) > 0; {
		name := todo[0]
		todo = todo[1:]
		if name == "" || name == "." {
			continue
		}
		if name == ".." {
			if len(at) > 1 {
				at = at[:len(at)-1]
			}
			continue
		}
		here := at[len(at)-1]
		next := here.children[name]
		if next == nil {
			if !create {
				return nil, nil
			}
			next = &node{kind: directory, layer: fs.layer, children: map[string]*node{}}
			if err := fs.set(here, name, next); err != nil {
				return nil, err
			}
		}
		switch next.kind {
		case directory:
			if at = append(at, next); len(at) > maxDepth {
				return nil, fmt.Errorf("directories are nested more than %d deep", maxDepth)
			}
		case symlink:
			if links++; links > maxSymlink {
				return nil, fmt.Errorf("too many symbolic links in %q", p)
			}
			if strings.HasPrefix(next.target, "/") {
				at = at[:1]
			}
			todo = append(strings.Split(next.target, "/"), todo...)
		default:
			if !create {
				return nil, nil
			}
			return nil, fmt.Errorf("%q is inside something that is not a directory", p)
		}
	}
	return at[len(at)-1], nil
}

// removeLower deletes an entry as far as lower layers wrote it.
func (fs *rootfs) removeLower(dir *node, name string) {
	n := dir.children[name]
	if n == nil {
		return
	}
	for child := range n.children {
		fs.removeLower(n, child)
	}
	if n.layer < fs.layer && len(n.children) == 0 {
		delete(dir.children, name)
	}
}

// programs lists the programs and shared libraries that are left, sorted by path.
func (fs *rootfs) programs(ctx context.Context) ([]program, error) {
	var found []program
	var walk func(string, *node) error
	walk = func(p string, n *node) error {
		// Links can make long paths out of short names, so the limit on names is not enough.
		if fs.built += len(p); fs.built > maxNames {
			return fmt.Errorf("the paths of all files together take more than %d MB", maxNames>>20)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if n.arch != "" {
			found = append(found, program{p, n.arch, n.layer, n.runnable})
		}
		for name, child := range n.children {
			if err := walk(p+"/"+name, child); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk("", fs.root); err != nil {
		return nil, err
	}
	sort.Slice(found, func(i, j int) bool { return found[i].path < found[j].path })
	return found, nil
}

// programArch names what a file is built for, or gives "" if it is not a program.
func programArch(h [20]byte) string {
	if isMacProgram(h) {
		return "macOS"
	}
	return elfArch(h)
}

// firstMacSlice says where the first part of a Mach-O file for several processors starts, or gives 0.
// Java classes start with the same four bytes, but no Mach-O header follows at the place read here.
func firstMacSlice(h [20]byte) int64 {
	at := int64(binary.BigEndian.Uint32(h[16:]))
	if binary.BigEndian.Uint32(h[:]) != 0xcafebabe || at < int64(len(h)) {
		return 0
	}
	return at
}

// isMacProgram recognises Mach-O programs for one processor.
func isMacProgram(h [20]byte) bool {
	magic := binary.LittleEndian.Uint32(h[:])
	return (magic == 0xfeedfacf || magic == 0xfeedface) && binary.LittleEndian.Uint32(h[12:]) == 2 // MH_EXECUTE
}

// elfArch names the architecture of an ELF program or shared library the way image platforms do.
// It returns "" for everything else, including object files, kernel modules and core dumps.
func elfArch(h [20]byte) string {
	if string(h[:4]) != "\x7fELF" {
		return ""
	}
	var order binary.ByteOrder = binary.LittleEndian
	bits, little := 32, h[5] != 2
	if h[4] == 2 {
		bits = 64
	}
	if !little {
		order = binary.BigEndian
	}
	if t := order.Uint16(h[16:]); t != 2 && t != 3 { // ET_EXEC, ET_DYN
		return ""
	}
	machine := order.Uint16(h[18:])
	if name := machines[elfID{machine, bits, little}]; name != "" {
		return name
	}
	return fmt.Sprintf("ELF machine %d (%d-bit)", machine, bits)
}

type elfID struct {
	machine uint16
	bits    int
	little  bool
}

// machines gives the names that image platforms use (GOARCH).
var machines = map[elfID]string{
	{3, 32, true}:   "386",
	{62, 64, true}:  "amd64",
	{62, 32, true}:  "x32", // no image platform
	{40, 32, true}:  "arm",
	{183, 64, true}: "arm64",
	{243, 64, true}: "riscv64",
	{21, 64, true}:  "ppc64le",
	{21, 64, false}: "ppc64",
	{22, 64, false}: "s390x",
	{258, 64, true}: "loong64",
	{8, 32, false}:  "mips",
	{8, 32, true}:   "mipsle",
	{8, 64, false}:  "mips64",
	{8, 64, true}:   "mips64le",
}

func known(arch string) bool {
	for _, name := range machines {
		if name == arch {
			return true
		}
	}
	return false
}
