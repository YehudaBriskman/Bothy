package install

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// The adopted realm. Keycloak imports realm-devbox.json at FIRST BOOT only, and
// a migrated box's realm came with the checkout's database, imported from the
// checkout's file. Two clients differ from what the installed stack expects
// (found in the lab, 2026-12):
//
//   - oauth2-proxy: the installed edge sends http://BOX_IP:80/oauth2/callback
//     (the port spelled out, so a non-80 --port works) where the checkout's
//     sends http://BOX_IP/oauth2/callback. Keycloak compares redirect URIs as
//     strings, so every sign-in on the migrated box died at invalid_redirect_uri.
//   - headlamp: the checkout imports it DISABLED and without a secret (its
//     `just up-headlamp` enables it); the installed stack imports it enabled
//     with HEADLAMP_OAUTH2_CLIENT_SECRET.
//
// Both are reconciled additively over Keycloak's admin API (the old redirect
// URI stays, so the checkout signs in again after --back), recorded in the
// migration record, and undone by the way back.

// RealmChange is what migrate changed in the adopted realm (no values).
type RealmChange struct {
	Redirects       []string `json:"redirects,omitempty"` // "clientId uri", added
	EnabledHeadlamp bool     `json:"enabled_headlamp,omitempty"`
	HeadlampSecret  bool     `json:"headlamp_secret,omitempty"` // set from the installed secret
}

type kcClient struct {
	ID           string   `json:"id"`
	ClientID     string   `json:"clientId"`
	Enabled      bool     `json:"enabled"`
	RedirectURIs []string `json:"redirectUris"`
}

type keycloakAdmin struct {
	base  string // http://host:port
	token string
	do    func(*http.Request) (*http.Response, error)
}

func (mo MigrateOptions) httpDo() func(*http.Request) (*http.Response, error) {
	if mo.HTTPDo != nil {
		return mo.HTTPDo
	}
	c := &http.Client{Timeout: 20 * time.Second}
	return c.Do
}

// kcLogin signs in to the master realm with the checkout's admin (the adopted
// database's): KEYCLOAK_ADMIN_USER (default admin) and DEV_LOGIN_PASSWORD.
// It retries while Keycloak starts.
func kcLogin(ctx context.Context, mo MigrateOptions, base string, env map[string]string) (*keycloakAdmin, error) {
	user := env["KEYCLOAK_ADMIN_USER"]
	if user == "" {
		user = "admin"
	}
	k := &keycloakAdmin{base: base, do: mo.httpDo()}
	form := url.Values{"grant_type": {"password"}, "client_id": {"admin-cli"}, "username": {user}, "password": {env["DEV_LOGIN_PASSWORD"]}}
	var last string
	for try := 0; try < verifyRetries; try++ {
		req, _ := http.NewRequestWithContext(ctx, "POST", base+"/realms/master/protocol/openid-connect/token", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		code, body, err := k.send(req)
		var tok struct {
			AccessToken string `json:"access_token"`
		}
		if err == nil && code == 200 && json.Unmarshal(body, &tok) == nil && tok.AccessToken != "" {
			k.token = tok.AccessToken
			return k, nil
		}
		if code == 401 {
			return nil, fmt.Errorf("Keycloak refused the admin %q with the checkout's DEV_LOGIN_PASSWORD (changed in Keycloak since?): set the oauth2-proxy client's redirect URI by hand in the admin console", user)
		}
		last = fmt.Sprintf("HTTP %d %v", code, err)
		mo.sleep(2 * time.Second)
	}
	return nil, fmt.Errorf("Keycloak's admin API at %s did not answer (%s)", base, last)
}

// checkoutKeycloak is the running checkout's Keycloak, by its published port
// (container port 8080); "" when the checkout runs none.
func (m *migration) checkoutKeycloak() string {
	for _, c := range m.running {
		if c.Service != "keycloak" {
			continue
		}
		for _, g := range portRe.FindAllStringSubmatch(c.Ports, -1) {
			if g[3] != "8080" || g[1] == "::" || g[1] == "[::]" {
				continue
			}
			host := g[1]
			if host == "" || host == "0.0.0.0" {
				host = "127.0.0.1"
			}
			return "http://" + host + ":" + g[2]
		}
	}
	return ""
}

// checkKeycloakAdmin is #590: the installed stack's keycloak-init signs in to
// the master realm as KEYCLOAK_ADMIN_USER with DEV_LOGIN_PASSWORD, and a
// long-lived box's admin password may have been changed in Keycloak since its
// first boot (it is only SET then). The rehearsal's forced failure stopped the
// checkout, failed at the install's keycloak-init and restored, 172 s of
// downtime later. So the running checkout's Keycloak is asked first, with one
// token request (read only: nothing is changed, the token is discarded and
// never printed), and a refusal says what to fix.
func (m *migration) checkKeycloakAdmin(ctx context.Context) {
	if m.env == nil || !m.st.hasModule("sso") {
		return
	}
	base := m.checkoutKeycloak()
	if base == "" {
		return
	}
	user := m.env["KEYCLOAK_ADMIN_USER"]
	if user == "" {
		user = "admin"
	}
	if m.env["DEV_LOGIN_PASSWORD"] == "" {
		m.refuse("the checkout's .env has no DEV_LOGIN_PASSWORD: the installed keycloak-init signs in to Keycloak's master realm with it")
		return
	}
	k := &keycloakAdmin{base: base, do: m.mo.httpDo()}
	form := url.Values{"grant_type": {"password"}, "client_id": {"admin-cli"}, "username": {user}, "password": {m.env["DEV_LOGIN_PASSWORD"]}}
	req, _ := http.NewRequestWithContext(ctx, "POST", base+"/realms/master/protocol/openid-connect/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	code, body, err := k.send(req)
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	switch {
	case err == nil && code == 200 && json.Unmarshal(body, &tok) == nil && tok.AccessToken != "":
		m.kcAdminOK = fmt.Sprintf("the master admin %q signs in with DEV_LOGIN_PASSWORD at %s (checked read only)", user, base)
	case err == nil && (code == 401 || code == 400):
		m.refuse("Keycloak's master admin %q does not sign in with the checkout's DEV_LOGIN_PASSWORD (HTTP %d at %s): the installed keycloak-init signs in with it and would fail after the checkout has stopped. Set it back first: docker exec -it keycloak /opt/keycloak/bin/kcadm.sh set-password -r master --username %s --new-password <DEV_LOGIN_PASSWORD> (after kcadm config credentials with the current password), or set DEV_LOGIN_PASSWORD in .env to the current one; KEYCLOAK_ADMIN_USER names the admin if it is not %q", user, code, base, user, user)
	default:
		m.refuse("the checkout's Keycloak at %s did not answer a sign-in check for its master admin (HTTP %d %v): the installed keycloak-init needs that sign-in; start the checkout's auth (`just up-auth`) and run migrate again", base, code, err)
	}
}

func (k *keycloakAdmin) send(req *http.Request) (int, []byte, error) {
	if k.token != "" {
		req.Header.Set("Authorization", "Bearer "+k.token)
	}
	resp, err := k.do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, b, err
}

func (k *keycloakAdmin) client(ctx context.Context, clientID string) (*kcClient, map[string]any, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", k.base+"/admin/realms/devbox/clients?clientId="+url.QueryEscape(clientID), nil)
	code, body, err := k.send(req)
	if err != nil || code != 200 {
		return nil, nil, fmt.Errorf("read client %s: HTTP %d %v", clientID, code, err)
	}
	var cs []kcClient
	var raw []map[string]any
	if json.Unmarshal(body, &cs) != nil || json.Unmarshal(body, &raw) != nil {
		return nil, nil, fmt.Errorf("read client %s: not JSON", clientID)
	}
	if len(cs) == 0 {
		return nil, nil, nil
	}
	return &cs[0], raw[0], nil
}

func (k *keycloakAdmin) update(ctx context.Context, c *kcClient, set map[string]any) error {
	b, _ := json.Marshal(set)
	req, _ := http.NewRequestWithContext(ctx, "PUT", k.base+"/admin/realms/devbox/clients/"+url.PathEscape(c.ID), bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	code, _, err := k.send(req)
	if err != nil || code/100 != 2 {
		return fmt.Errorf("update client %s: HTTP %d %v", c.ClientID, code, err)
	}
	return nil
}

// reconcileRealm makes the adopted realm accept the installed stack's clients.
func (m *migration) reconcileRealm(ctx context.Context, o Options, rec *MigrationRecord, p func(string, ...any)) error {
	base, ok := m.keycloakBase(o)
	if !ok {
		return nil // no Keycloak in the target
	}
	k, err := kcLogin(ctx, m.mo, base, m.env)
	if err != nil {
		return err
	}
	ch := &RealmChange{}
	rec.Realm = ch
	box := m.inputValue("BOX_IP")
	_, edgePort := m.installedEdge(o)
	want := map[string]string{
		"oauth2-proxy": fmt.Sprintf("http://%s:%d/oauth2/callback", box, edgePort),
		"headlamp":     fmt.Sprintf("http://%s:8110/oauth2/callback", box),
	}
	for _, id := range []string{"oauth2-proxy", "headlamp"} {
		c, _, err := k.client(ctx, id)
		if err != nil {
			return err
		}
		if c == nil {
			continue
		}
		set := map[string]any{}
		if !slices.Contains(c.RedirectURIs, want[id]) {
			set["redirectUris"] = append(slices.Clone(c.RedirectURIs), want[id])
			ch.Redirects = append(ch.Redirects, id+" "+want[id])
		}
		if id == "headlamp" && m.st.hasModule("k8s-ui") {
			if s, err := readSecret(o.secretPath("HEADLAMP_OAUTH2_CLIENT_SECRET")); err == nil && s != "" {
				set["secret"] = s
				ch.HeadlampSecret = true
			}
			if !c.Enabled {
				set["enabled"] = true
				ch.EnabledHeadlamp = true
			}
		}
		if len(set) == 0 {
			continue
		}
		if err := k.update(ctx, c, set); err != nil {
			return err
		}
		_ = writeMigration(m.mo, rec)
	}
	var did []string
	for _, r := range ch.Redirects {
		did = append(did, "redirect URI "+r)
	}
	if ch.EnabledHeadlamp {
		did = append(did, "headlamp enabled")
	}
	if ch.HeadlampSecret {
		did = append(did, "headlamp secret set from HEADLAMP_OAUTH2_CLIENT_SECRET")
	}
	if len(did) == 0 {
		did = append(did, "nothing to change")
	}
	p("   realm   devbox clients: %s", strings.Join(did, "; "))
	return nil
}

// revertRealm undoes reconcileRealm against the checkout's Keycloak (best
// effort: the old redirect URI was never removed, so sign-in works regardless).
func revertRealm(ctx context.Context, mo MigrateOptions, rec *MigrationRecord, env map[string]string, p func(string, ...any)) error {
	ch := rec.Realm
	if ch == nil || (len(ch.Redirects) == 0 && !ch.EnabledHeadlamp) {
		return nil
	}
	k, err := kcLogin(ctx, mo, "http://127.0.0.1:8090", env)
	if err != nil {
		return err
	}
	byClient := map[string][]string{}
	for _, r := range ch.Redirects {
		id, uri, _ := strings.Cut(r, " ")
		byClient[id] = append(byClient[id], uri)
	}
	if _, ok := byClient["headlamp"]; ch.EnabledHeadlamp && !ok {
		byClient["headlamp"] = nil
	}
	for id, drop := range byClient {
		c, _, err := k.client(ctx, id)
		if err != nil {
			return err
		}
		if c == nil {
			continue
		}
		set := map[string]any{}
		if len(drop) > 0 {
			keep := []string{}
			for _, u := range c.RedirectURIs {
				if !slices.Contains(drop, u) {
					keep = append(keep, u)
				}
			}
			set["redirectUris"] = keep
		}
		if id == "headlamp" && ch.EnabledHeadlamp {
			set["enabled"] = false
		}
		if err := k.update(ctx, c, set); err != nil {
			return err
		}
	}
	rec.Realm = nil
	p("   realm   devbox clients as the checkout had them (added redirect URIs removed%s)", map[bool]string{true: ", headlamp disabled again", false: ""}[ch.EnabledHeadlamp])
	return nil
}

func (m *migration) keycloakBase(o Options) (string, bool) {
	for i, r := range m.st.Meta.Publish {
		if r.Service != "keycloak" {
			continue
		}
		host := o.Bind
		if host == "" || host == "0.0.0.0" {
			host = "127.0.0.1"
		}
		return fmt.Sprintf("http://%s:%d", host, rowPort(o.Port, i, r)), true
	}
	return "", false
}

// installedEdge is the installed edge's published port (the first publish row).
func (m *migration) installedEdge(o Options) (string, int) {
	for i, r := range m.st.Meta.Publish {
		return r.Service, rowPort(o.Port, i, r)
	}
	return "", 80
}
