package install

import (
	"strings"
	"testing"
)

// #561: the host layer's `cluster` group mints the stack's cluster tokens. Its
// units are the person's (user units, no root), run the shipped script from the
// host code with the chosen profile as the kube context, and the minikube unit
// hands its profile to the node-IP helper (which named the dev box's before).
func TestHostClusterGroupMintsTokens(t *testing.T) {
	all, err := RenderHostUnits(testParams(), []string{HostCluster})
	if err != nil {
		t.Fatal(err)
	}
	p := testParams()
	got := map[string]RenderedUnit{}
	for _, u := range all {
		if u.Group == HostCluster {
			got[u.Name] = u
		}
	}
	svc, ok := got["bothy-cluster-auth.service"]
	if !ok {
		t.Fatalf("no bothy-cluster-auth.service in the cluster group: %v", got)
	}
	tmr, ok := got["bothy-cluster-auth.timer"]
	if !ok || !tmr.Enable || tmr.System {
		t.Fatalf("bothy-cluster-auth.timer: present %v, enabled %v, system %v", ok, tmr.Enable, tmr.System)
	}
	s := string(svc.Content)
	if svc.System || svc.Enable {
		t.Errorf("the token unit must be a user unit started by its timer (system %v, enable %v)", svc.System, svc.Enable)
	}
	for _, w := range []string{
		"ExecStart=/usr/bin/env bash " + p.Code + "/scripts/cluster-auth.sh",
		"Environment=KUBE_CONTEXT=" + p.ClusterProfile + "\n",
		"EnvironmentFile=" + p.EnvFile + "\n",
	} {
		if !strings.Contains(s, w) {
			t.Errorf("bothy-cluster-auth.service lacks %q:\n%s", w, s)
		}
	}
	mk := string(got["bothy-minikube.service"].Content)
	if !strings.Contains(mk, "Environment=MINIKUBE_PROFILE="+p.ClusterProfile+"\n") {
		t.Errorf("bothy-minikube.service does not pass its profile to minikube-node-ip.sh:\n%s", mk)
	}
	for n, u := range got {
		if strings.Contains(string(u.Content), "thales-scc") {
			t.Errorf("%s names the dev box's profile", n)
		}
	}
}
