package install

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// fakeKeycloak is the adopted realm as the checkout imported it: the
// oauth2-proxy client with the checkout's redirect URI (no port), headlamp
// disabled and without a secret. Nothing in a test reaches a real Keycloak.
type fakeKeycloak struct {
	t       *testing.T
	clients map[string]*fakeKcClient
	admin   string // the admin password it accepts
	calls   []string
}

type fakeKcClient struct {
	ID           string   `json:"id"`
	ClientID     string   `json:"clientId"`
	Enabled      bool     `json:"enabled"`
	RedirectURIs []string `json:"redirectUris"`
	Secret       string   `json:"secret,omitempty"`
}

func newFakeKeycloak(t *testing.T, boxIP, admin string) *fakeKeycloak {
	return &fakeKeycloak{t: t, admin: admin, clients: map[string]*fakeKcClient{
		"oauth2-proxy": {ID: "c-1", ClientID: "oauth2-proxy", Enabled: true, RedirectURIs: []string{"http://" + boxIP + "/oauth2/callback"}},
		"headlamp":     {ID: "c-2", ClientID: "headlamp", RedirectURIs: []string{"http://" + boxIP + ":8110/oauth2/callback"}},
	}}
}

func (k *fakeKeycloak) do(r *http.Request) (*http.Response, error) {
	k.calls = append(k.calls, r.Method+" "+r.URL.Path)
	resp := func(code int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	}
	if r.URL.Host != "127.0.0.1:8090" {
		k.t.Errorf("Keycloak admin call to %s", r.URL)
	}
	switch {
	case r.Method == "POST" && r.URL.Path == "/realms/master/protocol/openid-connect/token":
		b, _ := io.ReadAll(r.Body)
		f, _ := url.ParseQuery(string(b))
		if f.Get("username") != "admin" || f.Get("password") != k.admin {
			return resp(401, `{"error":"invalid_grant"}`)
		}
		return resp(200, `{"access_token":"tok"}`)
	case r.Header.Get("Authorization") != "Bearer tok":
		return resp(401, "")
	case r.Method == "GET" && r.URL.Path == "/admin/realms/devbox/clients":
		c := k.clients[r.URL.Query().Get("clientId")]
		if c == nil {
			return resp(200, "[]")
		}
		b, _ := json.Marshal([]*fakeKcClient{c})
		return resp(200, string(b))
	case r.Method == "PUT" && strings.HasPrefix(r.URL.Path, "/admin/realms/devbox/clients/"):
		id := strings.TrimPrefix(r.URL.Path, "/admin/realms/devbox/clients/")
		for _, c := range k.clients {
			if c.ID == id {
				if err := json.NewDecoder(r.Body).Decode(c); err != nil {
					return resp(400, "")
				}
				return resp(204, "")
			}
		}
		return resp(404, "")
	}
	return resp(404, "")
}

func (k *fakeKeycloak) has(client, uri string) bool {
	return slices.Contains(k.clients[client].RedirectURIs, uri)
}

func TestMigrateReconcilesTheAdoptedRealm(t *testing.T) {
	b := newMigBox(t)
	b.freshBackup()
	box := checkoutEnv["BOX_IP"]
	out, err := b.migrate()
	if err != nil {
		t.Fatalf("migrate: %v\n%s", err, out)
	}
	kc := b.kc
	if !kc.has("oauth2-proxy", "http://"+box+":80/oauth2/callback") || !kc.has("oauth2-proxy", "http://"+box+"/oauth2/callback") {
		t.Errorf("oauth2-proxy redirects: %v (want the installed one added, the checkout's kept)", kc.clients["oauth2-proxy"].RedirectURIs)
	}
	if h := kc.clients["headlamp"]; !h.Enabled || h.Secret != checkoutEnv["HEADLAMP_OAUTH2_CLIENT_SECRET"] || len(h.RedirectURIs) != 1 {
		t.Errorf("headlamp after migrate: %+v", h)
	}
	if strings.Contains(out, checkoutEnv["HEADLAMP_OAUTH2_CLIENT_SECRET"]) || strings.Contains(out, checkoutEnv["DEV_LOGIN_PASSWORD"]) {
		t.Errorf("a secret was printed:\n%s", out)
	}
	if !strings.Contains(out, "realm   devbox clients: redirect URI oauth2-proxy http://"+box+":80/oauth2/callback; headlamp enabled") {
		t.Errorf("no realm line:\n%s", out)
	}
	rec, _ := readMigration(b.mo.recordPath())
	if rec.Realm == nil || len(rec.Realm.Redirects) != 1 || !rec.Realm.EnabledHeadlamp {
		t.Fatalf("record: %+v", rec.Realm)
	}
	recJSON, _ := json.Marshal(rec)
	if strings.Contains(string(recJSON), checkoutEnv["HEADLAMP_OAUTH2_CLIENT_SECRET"]) {
		t.Errorf("the record holds a secret: %s", recJSON)
	}

	// the way back: as the checkout had it
	b.mo.Back = true
	if out, err := b.migrate(); err != nil {
		t.Fatalf("back: %v\n%s", err, out)
	}
	if kc.has("oauth2-proxy", "http://"+box+":80/oauth2/callback") || !kc.has("oauth2-proxy", "http://"+box+"/oauth2/callback") || kc.clients["headlamp"].Enabled {
		t.Errorf("after back: %+v %+v", kc.clients["oauth2-proxy"], kc.clients["headlamp"])
	}

	// again, then a second migrate changes nothing more
	b.mo.Back = false
	if out, err := b.migrate(); err != nil {
		t.Fatalf("again: %v\n%s", err, out)
	}
	if n := len(kc.clients["oauth2-proxy"].RedirectURIs); n != 2 {
		t.Errorf("redirects after again: %v", kc.clients["oauth2-proxy"].RedirectURIs)
	}
}

func TestMigrateRealmAdminRefusedRestores(t *testing.T) {
	b := newMigBox(t)
	b.freshBackup()
	b.kc.admin = "changed-in-keycloak"
	out, err := b.migrate()
	if err == nil || !strings.Contains(out, "FAILED at realm: Keycloak refused the admin \"admin\"") {
		t.Fatalf("want a realm failure: %v\n%s", err, out)
	}
	if b.runningNames() != checkoutRunning {
		t.Errorf("not restored: %s", b.runningNames())
	}
	if strings.Contains(out, checkoutEnv["DEV_LOGIN_PASSWORD"]) {
		t.Errorf("printed the password")
	}
}
