package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// AttestPolicy is what a SKIPPED attestation check means (a verdict of "not
// attested" from gh is fatal under every policy).
type AttestPolicy int

const (
	// AttestWarn: a skip is printed with the command to run by hand.
	AttestWarn AttestPolicy = iota
	// AttestClosed: a skip of a release download (https) is fatal; a local
	// checksums.txt is still skipped. `bothy install` and `bothy migrate`.
	AttestClosed
	// AttestRequire: every skip is fatal (--require-attestation).
	AttestRequire
)

// attestPolicy: --require-attestation wins; then the command's own default
// (install and migrate fail closed unless --skip-attestation).
func (o Options) attestPolicy() AttestPolicy {
	switch {
	case o.RequireAttestation:
		return AttestRequire
	case o.AttestFailClosed && !o.SkipAttestation:
		return AttestClosed
	}
	return AttestWarn
}

// AttestRepo is the GitHub repository whose release attestations are trusted.
const AttestRepo = "BothyBox/bothy"

// checkAttestation is decision Q2: the hash line in checksums.txt is the anchor,
// and the release attests checksums.txt. When a working `gh` is present it is
// asked to verify that attestation. Otherwise the check is SKIPPED with a
// one-line reason and the exact command to run by hand. It never reports a check
// it did not make, and it never touches the sha256 checks (those are separate and
// always run). Only a verdict from gh ("this is not attested") is fatal, unless
// requireAttest turns every skip into a failure too (--require-attestation).
//
// Telling "gh cannot verify" from "gh verified and said no" (see classifyGh):
// gh documents exit 0 ok, 1 failure, 2 cancelled, 4 authentication required, and
// uses 1 for both a refused verdict AND for plumbing errors, so the exit code
// alone cannot separate them; the output is read for the known verdict forms.
//
// The check sits behind this one function so a built-in verifier can replace the
// `gh` call later without touching install or update.
//
// pol says what a skip means. `bothy install` and `bothy migrate` fail closed
// (#542 decision 5, matching scripts/install.sh): a release DOWNLOAD whose
// attestation cannot be verified is refused unless --skip-attestation is given.
// A local checksums.txt has nothing to attest and is skipped there too, as
// install.sh skips a BOTHY_RELEASE_URL source. update, module and host keep
// warning (the updater runs them unattended, with no gh login).
func checkAttestation(ctx context.Context, h Host, checksumsSrc string, checksums []byte, out io.Writer, pol AttestPolicy) error {
	p := func(f string, a ...any) { fmt.Fprintf(out, f+"\n", a...) }
	cmd := fmt.Sprintf("gh attestation verify checksums.txt --repo %s   (run it in a directory holding the release's checksums.txt)", AttestRepo)
	release := false
	skip := func(reason string) error {
		switch {
		case pol == AttestRequire:
			return fmt.Errorf("attestation: %s, and --require-attestation is set. Verify it yourself with: %s", reason, cmd)
		case pol == AttestClosed && release:
			return fmt.Errorf("attestation: %s, so this release download cannot be verified - nothing was changed. Fix that and run it again, or pass --skip-attestation to go on with the sha256 checks alone. To check it yourself: %s", reason, cmd)
		}
		p("attestation: SKIPPED. %s. The sha256 checks still ran. To check the release's attestation yourself: %s", reason, cmd)
		return nil
	}
	if u, err := url.Parse(checksumsSrc); err != nil || u.Scheme != "https" {
		return skip("checksums.txt came from a local file, not a release download, so there is nothing to attest")
	}
	release = true
	if _, err := h.Run(ctx, "gh", "--version"); err != nil {
		return skip("`gh` is not installed")
	}
	dir, err := os.MkdirTemp("", "bothy-attest-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	f := filepath.Join(dir, "checksums.txt")
	if err := os.WriteFile(f, checksums, 0o600); err != nil {
		return err
	}
	o, err := h.Run(ctx, "gh", "attestation", "verify", f, "--repo", AttestRepo)
	if err == nil {
		p("attestation: verified by gh (checksums.txt is attested by %s)", AttestRepo)
		return nil
	}
	verdict, why := classifyGh(o, err)
	if verdict {
		return fmt.Errorf("attestation: `gh attestation verify` says checksums.txt is NOT attested by %s (%s): %s", AttestRepo, why, strings.TrimSpace(firstLine(string(o))))
	}
	return skip(fmt.Sprintf("`gh` could not verify it (%s: %s)", why, strings.TrimSpace(firstLine(string(o)))))
}

// classifyGh decides whether a failed `gh attestation verify` is a verdict
// (true: refuse) or gh being unable to verify (false: skip). Measured on gh
// 2.96 and by the lab on 2.45 / 2.104:
//
//	not a verdict (skip): exit 4 (not logged in); "unknown command" / "unknown
//	  flag" (gh older than 2.49, no `attestation`); exit 127 or a start failure;
//	  "HTTP 401/403/5xx", "error creating Sigstore verifier", a dial/timeout/
//	  TLS/DNS error, anything else unrecognised.
//	verdict (refuse): "no attestations found"; "verifying with issuer" (the
//	  signature or the identity/workflow policy did not match); "failed to
//	  verify"; "verification failed"; "HTTP 404" from the attestations API
//	  (for a public repository and a working login, 404 means gh found no
//	  attestation for this checksums.txt digest, which is what a tampered
//	  file looks like).
//
// Unrecognised exit-1 output is treated as NOT a verdict: refusing on a
// message nobody has seen would fail every stock machine again, and the sha256
// checks still anchor the install. --require-attestation closes that gap for
// anyone who prefers it.
func classifyGh(out []byte, err error) (verdict bool, why string) {
	var ee interface{ ExitCode() int }
	code := -1
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	}
	low := strings.ToLower(string(out))
	switch {
	case code == 4 || strings.Contains(low, "gh auth login"):
		return false, "gh is not logged in; run `gh auth login`"
	case strings.Contains(low, "unknown command") || strings.Contains(low, "unknown flag"):
		return false, "this gh is too old and has no `attestation` command; gh 2.49 or newer is needed"
	case code == 127 || code == -1:
		return false, "gh could not be run"
	}
	for _, m := range []string{"no attestations found", "verifying with issuer", "failed to verify", "verification failed", "http 404"} {
		if strings.Contains(low, m) {
			return true, "gh exit " + strconv.Itoa(code)
		}
	}
	return false, "gh exit " + strconv.Itoa(code)
}
