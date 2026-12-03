package install

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// The host layer (#537, decision 4 of #530): the host-side code the units run
// (backup.sh and its libs, the collector, the updater package, ...) ships as a
// release asset, bothy-host_<version>.tar.gz, listed in the release's
// checksums.txt (which the release attests) and named in the manifest's
// `assets.host`. It is unpacked to <root>/host/<version>/ and the units run
// <root>/host/current/..., a relative symlink switched with one rename - the
// layout the box updater already uses for its own copy (updater/install.py):
//
//	<root>/host/
//	    <version>/        one unpacked asset per release, HOST.json at the top
//	    current  -> <version>   what the units run
//	    previous -> <version>   what a rollback switches back to
//
// scripts/build-host.sh builds it; host/asset.list says what is in it.

// HostAssetName is the release asset for a version.
func HostAssetName(version string) string {
	return "bothy-host_" + strings.TrimPrefix(version, "v") + ".tar.gz"
}

const hostAssetLimit = 32 << 20 // ~0.3 MB today; a cap, so an endless body cannot fill memory or disk

var hostVersionRe = regexp.MustCompile(`^(0|[1-9][0-9]{0,7})\.(0|[1-9][0-9]{0,7})\.(0|[1-9][0-9]{0,7})$`)

func (o Options) hostDir() string { return filepath.Join(o.DataDir, "host") }

// hostAssetSrc is where the asset is fetched from: an explicit source, else the
// sibling of checksums.txt (the same release directory, local or https).
func (o Options) hostAssetSrc(override, version string) string {
	if override != "" {
		return override
	}
	name := HostAssetName(version)
	if u, err := url.Parse(o.ChecksumsSrc); err == nil && u.Scheme == "https" {
		u.Path = path.Join(path.Dir(u.Path), name)
		return u.String()
	}
	return filepath.Join(filepath.Dir(strings.TrimPrefix(o.ChecksumsSrc, "file://")), name)
}

// fetchAsset is Fetch with a larger cap: the host asset is an archive, not metadata.
func fetchAsset(src string) ([]byte, error) {
	u, err := url.Parse(src)
	if err == nil && u.Scheme == "https" {
		c := &http.Client{Timeout: 120 * time.Second}
		resp, err := c.Get(src)
		if err != nil {
			return nil, fmt.Errorf("%s", withHint(err.Error()))
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("GET %s: %s", src, resp.Status)
		}
		return readCapped(resp.Body, hostAssetLimit)
	}
	if err == nil && u.Scheme == "http" {
		return nil, fmt.Errorf("%s: plain http is refused for a release asset", src)
	}
	f, err := os.Open(strings.TrimPrefix(src, "file://"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readCapped(f, hostAssetLimit)
}

// HostManifest is HOST.json inside the asset.
type HostManifest struct {
	Schema  int    `json:"schema"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Files   []struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
		Mode   string `json:"mode"`
	} `json:"files"`
}

// verifyHostAsset: the archive's sha256 must be its line in checksums.txt (the
// attested file the manifest is verified against too). Returns the hex sum.
func verifyHostAsset(b, checksums []byte, version string) (string, error) {
	name := HostAssetName(version)
	want, err := ChecksumFor(checksums, name)
	if err != nil {
		return "", fmt.Errorf("host layer: %w (a release before the host asset existed cannot install host units)", err)
	}
	s := sha256.Sum256(b)
	got := hex.EncodeToString(s[:])
	if got != want {
		return "", fmt.Errorf("host layer: %s does not match checksums.txt (got %s, checksums say %s): refusing to unpack it", name, got, want)
	}
	return got, nil
}

// unpackHostAsset extracts into dst (which must not exist), refusing anything
// but plain directories and regular files under relative, clean names; then it
// checks every file against HOST.json and HOST.json's version.
func unpackHostAsset(b []byte, dst, version string) error {
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("host layer: not a gzip archive: %w", err)
	}
	tr := tar.NewReader(zr)
	if err := os.Mkdir(dst, 0o755); err != nil {
		return err
	}
	seen := map[string]string{}
	var total int64
	for {
		hd, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("host layer: reading the archive: %w", err)
		}
		name := strings.TrimSuffix(hd.Name, "/")
		if name == "" || name == "." || strings.HasPrefix(name, "/") || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("host layer: unsafe member %q", hd.Name)
		}
		p := filepath.Join(dst, filepath.FromSlash(name))
		switch hd.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if total += hd.Size; total > 4*hostAssetLimit {
				return fmt.Errorf("host layer: the archive unpacks to more than %d bytes", 4*hostAssetLimit)
			}
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(0o644)
			if hd.Mode&0o100 != 0 {
				mode = 0o755
			}
			f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
			if err != nil {
				return err
			}
			h := sha256.New()
			_, cerr := io.Copy(io.MultiWriter(f, h), io.LimitReader(tr, hd.Size))
			if err := errors.Join(cerr, f.Close()); err != nil {
				return err
			}
			seen[name] = hex.EncodeToString(h.Sum(nil))
		default:
			return fmt.Errorf("host layer: member %q is not a file or directory (type %c): refused", hd.Name, hd.Typeflag)
		}
	}
	mb, err := os.ReadFile(filepath.Join(dst, "HOST.json"))
	if err != nil {
		return fmt.Errorf("host layer: the archive has no HOST.json")
	}
	var hm HostManifest
	if err := json.Unmarshal(mb, &hm); err != nil || hm.Schema != 1 {
		return fmt.Errorf("host layer: HOST.json is not schema 1")
	}
	if strings.TrimPrefix(hm.Version, "v") != strings.TrimPrefix(version, "v") {
		return fmt.Errorf("host layer: the asset says version %s, the release is %s", hm.Version, version)
	}
	listed := map[string]bool{"HOST.json": true}
	for _, f := range hm.Files {
		listed[f.Path] = true
		if seen[f.Path] != f.SHA256 {
			return fmt.Errorf("host layer: %s does not match HOST.json", f.Path)
		}
	}
	for n := range seen {
		if !listed[n] {
			return fmt.Errorf("host layer: %s is in the archive but not in HOST.json", n)
		}
	}
	return nil
}

// hostLink reads <root>/host/<name> (current, previous): the version it names, or "".
func (o Options) hostLink(name string) string {
	t, err := os.Readlink(filepath.Join(o.hostDir(), name))
	if err != nil {
		return ""
	}
	return filepath.Base(t)
}

// HostInstalled reports whether this box runs a host layer (`bothy host install`).
func (o Options) HostInstalled() bool { return o.hostLink("current") != "" }

const hostSumFile = ".asset-sha256"

// stageHost makes <root>/host/<version>/ hold the verified asset for version.
// Idempotent: an existing copy with the same archive sum is kept. It never
// touches `current`.
func stageHost(o Options, version, srcOverride string, checksums []byte, p func(string, ...any)) error {
	if !hostVersionRe.MatchString(strings.TrimPrefix(version, "v")) {
		return fmt.Errorf("host layer: %q is not a release version", version)
	}
	version = strings.TrimPrefix(version, "v")
	dst := filepath.Join(o.hostDir(), version)
	want, err := ChecksumFor(checksums, HostAssetName(version))
	if err != nil {
		return fmt.Errorf("host layer: %w (a release before the host asset existed cannot install host units)", err)
	}
	if have, err := os.ReadFile(filepath.Join(dst, hostSumFile)); err == nil && strings.TrimSpace(string(have)) == want {
		p("   host layer %s already unpacked in %s (sha256 %s)", version, dst, want[:12])
		return nil
	}
	if o.hostLink("current") == version {
		return fmt.Errorf("host layer: %s is what the units run, but it does not carry the archive sum checksums.txt names: refusing to replace it in place", dst)
	}
	src := o.hostAssetSrc(srcOverride, version)
	b, err := fetchAsset(src)
	if err != nil {
		return fmt.Errorf("host layer: fetch %s: %w", src, err)
	}
	sum, err := verifyHostAsset(b, checksums, version)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(o.hostDir(), 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(o.hostDir(), fmt.Sprintf(".unpack-%s-%d", version, os.Getpid()))
	_ = os.RemoveAll(tmp)
	if err := unpackHostAsset(b, tmp, version); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	if err := os.WriteFile(filepath.Join(tmp, hostSumFile), []byte(sum+"\n"), 0o644); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	if err := os.RemoveAll(dst); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	p("   host layer %s: %s verified (sha256 %s matches checksums.txt), unpacked to %s", version, HostAssetName(version), sum[:12], dst)
	return nil
}

// pointHost atomically makes <root>/host/<name> a RELATIVE link to version
// (the root can move as a whole), or removes it for "".
func pointHost(o Options, name, version string) error {
	link := filepath.Join(o.hostDir(), name)
	if version == "" {
		if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if _, err := os.Stat(filepath.Join(o.hostDir(), version, "HOST.json")); err != nil {
		return fmt.Errorf("host layer: %s is not unpacked: %w", version, err)
	}
	tmp := fmt.Sprintf("%s.tmp.%d", link, os.Getpid())
	_ = os.Remove(tmp)
	if err := os.Symlink(version, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncDir(o.hostDir())
}

// switchHost makes `current` name version and `previous` name what current
// named before. Returns that previous version ("" when there was none). Each
// link changes with one rename, `current` last, so a crash in between leaves
// the units running a complete copy (old or new), never a half. It prunes
// nothing: until the switch is kept (pruneHost), a rollback must still reach
// what `previous` named before it (lab acceptance, #544: a failed update left
// current = previous = the running version, and the older copy deleted).
func switchHost(o Options, version string) (string, error) {
	old := o.hostLink("current")
	if old == version {
		return old, nil
	}
	if old != "" {
		if err := pointHost(o, "previous", old); err != nil {
			return old, err
		}
	}
	if err := pointHost(o, "current", version); err != nil {
		return old, err
	}
	return old, nil
}

// rollbackHost puts `current` back on prev (the value switchHost returned) and
// `previous` back on prevPrev (what it named before the switch; "" leaves it),
// then prunes the copy the failed switch unpacked.
func rollbackHost(o Options, prev, prevPrev string) error {
	if err := pointHost(o, "current", prev); err != nil {
		return err
	}
	if prevPrev != "" && prevPrev != prev {
		if err := pointHost(o, "previous", prevPrev); err != nil {
			return err
		}
	}
	pruneHost(o)
	return nil
}

// pruneHost keeps the two copies a rollback can reach (current, previous) and
// removes other unpacked versions and abandoned unpack directories.
func pruneHost(o Options) {
	keep := map[string]bool{o.hostLink("current"): true, o.hostLink("previous"): true}
	ents, err := os.ReadDir(o.hostDir())
	if err != nil {
		return
	}
	var gone []string
	for _, e := range ents {
		n := e.Name()
		if !e.IsDir() || e.Type()&os.ModeSymlink != 0 || keep[n] {
			continue
		}
		if hostVersionRe.MatchString(n) || strings.HasPrefix(n, ".unpack-") {
			gone = append(gone, n)
		}
	}
	sort.Strings(gone)
	for _, n := range gone {
		_ = os.RemoveAll(filepath.Join(o.hostDir(), n))
	}
}
