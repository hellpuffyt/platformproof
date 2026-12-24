package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

const (
	maxJSON     = 8 << 20   // a manifest, an image configuration or a login token
	maxUnpacked = 100 << 30 // all layers of one platform, after decompression
	zstdWindow  = 128 << 20 // the most memory one zstd layer may ask for
)

var (
	repoRE   = regexp.MustCompile(`^[a-z0-9]+(([._]|__|-+)[a-z0-9]+)*(/[a-z0-9]+(([._]|__|-+)[a-z0-9]+)*)*$`)
	tagRE    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	hostRE   = regexp.MustCompile(`^([A-Za-z0-9.-]+|\[[0-9a-fA-F:]+\])(:[0-9]+)?$`)
	paramRE  = regexp.MustCompile(`([a-zA-Z]+)="([^"]*)"`)
)

type image struct{ host, repo, ref string }

// parseImage reads an image name the way Docker does: "redis" is docker.io/library/redis:latest.
func parseImage(s string) (image, error) {
	im := image{host: "registry-1.docker.io", ref: "latest"}
	rest, digest, pinned := strings.Cut(s, "@")
	first, after, slash := strings.Cut(rest, "/")
	hub := true
	if slash && (strings.ContainsAny(first, ".:") || first == "localhost") {
		rest = after
		if first != "docker.io" && first != "index.docker.io" {
			im.host, hub = first, false
		}
	}
	if i := strings.LastIndex(rest, ":"); i >= 0 {
		rest, im.ref = rest[:i], rest[i+1:]
	}
	if hub && !strings.Contains(rest, "/") {
		rest = "library/" + rest
	}
	im.repo = rest
	switch {
	case !hostRE.MatchString(im.host), !repoRE.MatchString(im.repo), !tagRE.MatchString(im.ref):
		return im, fmt.Errorf("%q is not an image name", s)
	case pinned && !digestRE.MatchString(digest):
		return im, fmt.Errorf("%q is not a sha256 digest", digest)
	case pinned:
		im.ref = digest
	}
	return im, nil
}

type descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
	Platform  *struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
		Variant      string `json:"variant"`
	} `json:"platform"`
}

// manifest is an image index, a Docker manifest list or an image manifest.
type manifest struct {
	Manifests []descriptor `json:"manifests"`
	Config    *descriptor  `json:"config"`
	Layers    []descriptor `json:"layers"`
}

type registry struct {
	image
	scheme     string
	user, pass string
	auth       string // the Authorization header that worked last
	http       *http.Client
}

func newRegistry(im image, user, pass string) *registry {
	r := &registry{image: im, scheme: "https", user: user, pass: pass}
	name := im.host
	if h, _, err := net.SplitHostPort(im.host); err == nil {
		name = h
	}
	if name == "localhost" || net.ParseIP(strings.Trim(name, "[]")).IsLoopback() {
		r.scheme = "http" // as Docker does for a registry on this computer
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = time.Minute
	r.http = &http.Client{Transport: t, CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		if next.URL.Scheme != "https" && r.scheme == "https" {
			return errors.New("redirect to an address without https")
		}
		if next.URL.Host != via[0].URL.Host { // Go keeps it for other ports and for subdomains
			next.Header.Del("Authorization")
		}
		return nil
	}}
	return r
}

// do keeps addresses out of errors: the address of a layer in cloud storage carries a signature.
func (r *registry) do(req *http.Request) (*http.Response, error) {
	resp, err := r.http.Do(req)
	var failed *url.Error
	if !errors.As(err, &failed) {
		return resp, err
	}
	host := r.host
	if at, err := url.Parse(failed.URL); err == nil {
		host = at.Host
	}
	if strings.Contains(failed.Err.Error(), "Location header") {
		return nil, fmt.Errorf("%s: redirects to an address that cannot be read", host)
	}
	return nil, fmt.Errorf("%s: %w", host, failed.Err)
}

func (r *registry) get(ctx context.Context, what string) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, "GET", r.scheme+"://"+r.host+"/v2/"+r.repo+"/"+what, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "platformproof/"+version)
		if strings.HasPrefix(what, "manifests/") {
			req.Header.Set("Accept", "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, "+
				"application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json")
		}
		if r.auth != "" {
			req.Header.Set("Authorization", r.auth)
		}
		resp, err := r.do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			if err := r.login(ctx, resp.Header.Get("WWW-Authenticate")); err != nil {
				return nil, err
			}
			continue
		}
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return nil, fmt.Errorf("%s: no access (HTTP %d): the image does not exist or needs a login", r.host, resp.StatusCode)
		case http.StatusNotFound:
			return nil, fmt.Errorf("%s: %s/%s was not found", r.host, r.repo, what)
		case http.StatusTooManyRequests:
			return nil, fmt.Errorf("%s: too many requests, try again later", r.host)
		}
		return nil, fmt.Errorf("%s: HTTP %d for %s/%s", r.host, resp.StatusCode, r.repo, what)
	}
}

// login answers a registry that asks for a token, which public registries do for anonymous readers too.
func (r *registry) login(ctx context.Context, challenge string) error {
	method, rest, _ := strings.Cut(challenge, " ")
	if strings.EqualFold(method, "basic") && r.user != "" {
		req := http.Request{Header: http.Header{}}
		req.SetBasicAuth(r.user, r.pass)
		r.auth = req.Header.Get("Authorization")
		return nil
	}
	if !strings.EqualFold(method, "bearer") {
		return fmt.Errorf("%s: this registry needs a login", r.host)
	}
	param := map[string]string{}
	for _, m := range paramRE.FindAllStringSubmatch(rest, -1) {
		param[strings.ToLower(m[1])] = m[2]
	}
	realm, err := url.Parse(param["realm"])
	if err != nil || realm.Host == "" || realm.Scheme != "https" && r.scheme == "https" {
		return fmt.Errorf("%s: sends an unusable login address", r.host)
	}
	q := realm.Query()
	q.Set("service", param["service"])
	q.Set("scope", "repository:"+r.repo+":pull")
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, "GET", realm.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "platformproof/"+version)
	if r.user != "" {
		req.SetBasicAuth(r.user, r.pass)
	}
	resp, err := r.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: login at %s failed (HTTP %d)", r.host, realm.Host, resp.StatusCode)
	}
	var token struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSON)).Decode(&token); err != nil {
		return fmt.Errorf("%s: login at %s: %w", r.host, realm.Host, err)
	}
	if token.Token == "" {
		token.Token = token.AccessToken
	}
	r.auth = "Bearer " + token.Token
	return nil
}

// document fetches a small JSON document, checks it against want (if known) and returns its digest.
func (r *registry) document(ctx context.Context, what, want string, into any) (string, error) {
	resp, err := r.get(ctx, what)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxJSON+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxJSON {
		return "", fmt.Errorf("%s is larger than %d MB", what, maxJSON>>20)
	}
	sum := sha256.Sum256(b)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	if want != "" && digest != want {
		return "", fmt.Errorf("%s: the content does not match its digest", what)
	}
	if err := json.Unmarshal(b, into); err != nil {
		return "", fmt.Errorf("%s: %w", what, err)
	}
	return digest, nil
}

// layer streams one layer into fs. Nothing is written to disk.
func (r *registry) layer(ctx context.Context, d descriptor, fs *rootfs, unpacked *int64) error {
	resp, err := r.get(ctx, "blobs/"+d.Digest)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	hash := sha256.New()
	// One byte more than announced is enough to notice a layer that is too long.
	raw := &counter{r: io.TeeReader(resp.Body, hash), left: d.Size + 1, ctx: ctx}
	in := bufio.NewReaderSize(raw, 64<<10)

	unpackErr := func() error {
		content, err := decompress(in)
		if err != nil {
			return err
		}
		defer content.Close()
		tarball := &counter{r: content, left: *unpacked, ctx: ctx}
		defer func() { *unpacked = tarball.left }()
		if err := fs.apply(tarball); err != nil {
			return err
		}
		_, err = io.Copy(io.Discard, tarball) // padding after the archive
		return err
	}()
	// Read to the end even after an error: a damaged download explains a damaged archive.
	_, err = io.Copy(io.Discard, in)
	if err == nil && "sha256:"+hex.EncodeToString(hash.Sum(nil)) != d.Digest {
		err = errors.New("the content does not match its digest")
	}
	if err == nil {
		err = unpackErr
	}
	if err != nil {
		return fmt.Errorf("layer %s: %w", d.Digest, err)
	}
	return nil
}

// decompress goes by the first bytes, because the media type in a manifest can be wrong.
func decompress(in *bufio.Reader) (io.ReadCloser, error) {
	magic, err := in.Peek(4)
	if err != nil && err != io.EOF {
		return nil, err
	}
	switch {
	case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
		return gzip.NewReader(in)
	case bytes.Equal(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}), len(magic) == 4 && magic[0]&0xf0 == 0x50 && bytes.Equal(magic[1:], []byte{0x2a, 0x4d, 0x18}):
		z, err := zstd.NewReader(in, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(zstdWindow))
		if err != nil {
			return nil, err
		}
		return z.IOReadCloser(), nil
	}
	return io.NopCloser(in), nil // a plain tar archive; anything else fails there
}

var errTooLong = errors.New("more data than announced or allowed")

// counter fails instead of reading more than left bytes, or after the time is up.
type counter struct {
	r    io.Reader
	left int64
	ctx  context.Context
}

func (c *counter) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := c.r.Read(p)
	if c.left -= int64(n); c.left <= 0 {
		return 0, errTooLong
	}
	return n, err
}
