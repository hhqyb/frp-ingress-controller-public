package gateway

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	apps "k8s.io/api/apps/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	u "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"
	"sigs.k8s.io/yaml"
)

func TestLifecycle(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gateways: "FrpGatewayList", deployments: "DeploymentList", configs: "ConfigMapList", certificates: "CertificateList"})
	m := manager{client: client, ns: "frp-system", scope: "frp-system", log: slog.Default()}
	out, err := exec.Command("helm", "template", "demo", "../../deploy/chart", "-n", m.ns, "--show-only", "templates/manager.yaml").CombinedOutput()
	if err != nil {
		t.Fatalf("%s", out)
	}
	for _, part := range strings.Split(string(out), "---\n") {
		var dep apps.Deployment
		if err := yaml.Unmarshal([]byte(part), &dep); err != nil {
			t.Fatal(err)
		}
		if dep.Kind != "Deployment" {
			continue
		}
		for _, e := range dep.Spec.Template.Spec.Containers[0].Env {
			switch e.Name {
			case "WORKER":
				if err := json.Unmarshal([]byte(e.Value), &m.base); err != nil {
					t.Fatal(err)
				}
			case "RUNNER":
				m.runner = e.Value
			}
		}
	}
	if m.runner == "" || m.base.Spec.Template.Spec.ServiceAccountName != "demo" {
		t.Fatal("worker identity")
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	count := func(r schema.GroupVersionResource, n int) []u.Unstructured {
		t.Helper()
		l, e := m.resource(r).List(ctx, meta.ListOptions{})
		check(e)
		if len(l.Items) != n {
			t.Fatalf("%s got %d want %d", r.Resource, len(l.Items), n)
		}
		return l.Items
	}
	check(m.sync(ctx))
	count(deployments, 0)
	g := &u.Unstructured{Object: map[string]any{"apiVersion": "networking.frp.io/v1alpha1", "kind": "FrpGateway", "metadata": map[string]any{"name": "east", "namespace": m.ns, "uid": "a"}, "spec": map[string]any{"server": map[string]any{"address": "frps.example.org", "tokenSecret": "auth"}, "domains": []any{"example.com", "example.net"}, "certificate": map[string]any{"clusterIssuer": "issuer"}}}}
	api := m.resource(gateways)
	_, err = api.Create(ctx, g, meta.CreateOptions{})
	check(err)
	check(m.sync(ctx))
	count(certificates, 2)
	count(configs, 2)
	for _, d := range count(deployments, 2) {
		if !meta.IsControlledBy(&d, g) {
			t.Fatal("missing owner")
		}
		d.SetGeneration(1)
		d.Object["status"] = map[string]any{"observedGeneration": int64(1), "updatedReplicas": int64(1), "replicas": int64(1), "readyReplicas": int64(1)}
		_, err = m.resource(deployments).Update(ctx, &d, meta.UpdateOptions{})
		check(err)
	}
	check(m.sync(ctx))
	g, err = api.Get(ctx, "east", meta.GetOptions{})
	check(err)
	if ready, _, _ := u.NestedBool(g.Object, "status", "ready"); !ready {
		t.Fatalf("%v", g.Object["status"])
	}
	start := len(client.Actions())
	check(m.sync(ctx))
	for _, a := range client.Actions()[start:] {
		if a.GetVerb() != "list" && a.GetVerb() != "get" {
			t.Fatal("non-idempotent sync", a.GetVerb())
		}
	}
	update := func() { t.Helper(); _, e := api.Update(ctx, g, meta.UpdateOptions{}); check(e); check(m.sync(ctx)) }
	spec := g.Object["spec"].(map[string]any)
	spec["domains"] = []any{"example.net", "sub.example.net"}
	update()
	count(deployments, 2)
	spec["domains"] = []any{"example.net"}
	spec["http"] = map[string]any{"mode": "disabled"}
	spec["certificate"] = map[string]any{"secretName": "my-cert"}
	update()
	count(deployments, 1)
	count(certificates, 0)
	cfg, _, _ := u.NestedString(count(configs, 1)[0].Object, "data", "frpc.toml")
	if strings.Contains(cfg, "8082") || !strings.Contains(cfg, "*.example.net") {
		t.Fatal(cfg)
	}
	g.SetName("west")
	g.SetUID("b")
	delete(g.Object, "status")
	_, err = api.Create(ctx, g, meta.CreateOptions{})
	check(err)
	check(m.sync(ctx))
	count(deployments, 1)
	w, err := api.Get(ctx, "west", meta.GetOptions{})
	check(err)
	if msg, _, _ := u.NestedString(w.Object, "status", "message"); !strings.Contains(msg, "claimed") {
		t.Fatal(msg)
	}
}
func TestServerTLSVerify(t *testing.T) {
	base := func() *Spec {
		s := &Spec{Domains: []string{"example.com"}, Certificate: struct{ ClusterIssuer, SecretName string }{SecretName: "web"}, HTTP: struct{ Mode string }{Mode: "disabled"}}
		s.Server.Address = "frps.example.com"
		s.Server.TokenSecret = "auth"
		return s
	}
	s := base()
	if err := s.validate("*"); err != nil {
		t.Fatal(err)
	}
	cfg := s.config("demo", "example.com")
	if !strings.Contains(cfg, "transport.tls.useSystemCa = true") || !strings.Contains(cfg, "transport.tls.serverName = \"frps.example.com\"") {
		t.Fatalf("default verification not enabled: %s", cfg)
	}
	no := false
	s.Server.TLS.Verify = &no
	if err := s.validate("*"); err != nil {
		t.Fatal(err)
	}
	cfg = s.config("demo", "example.com")
	if !strings.Contains(cfg, "transport.tls.useSystemCa = false") || strings.Contains(cfg, "trustedCaFile") || !strings.Contains(cfg, "transport.tls.enable = true") {
		t.Fatalf("verify=false config unexpected: %s", cfg)
	}
	if bin := os.Getenv("FRP_TEST_BIN_DIR"); bin != "" {
		dir := t.TempDir()
		path := filepath.Join(dir, "frpc.toml")
		cfg = strings.ReplaceAll(cfg, "/etc/frp/auth/token", filepath.Join(dir, "token"))
		if err := os.WriteFile(filepath.Join(dir, "token"), []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
			t.Fatal(err)
		}
		if out, e := exec.Command(filepath.Join(bin, "frpc"), "verify", "-c", path).CombinedOutput(); e != nil {
			t.Fatalf("verify=false config: %s", out)
		}
	}
	if verifyEnabled(nil) != true || verifyEnabled(&no) {
		t.Fatal("verify default mismatch")
	}
	s.Server.TLS.CASecretName = "ca"
	if err := s.validate("*"); err == nil {
		t.Fatal("accepted caSecretName with verify=false")
	}
	yes := true
	s.Server.TLS.Verify = &yes
	if err := s.validate("*"); err != nil {
		t.Fatal(err)
	}
	cfg = s.config("demo", "example.com")
	if !strings.Contains(cfg, "transport.tls.useSystemCa = true") || !strings.Contains(cfg, "trustedCaFile = \"/etc/frp/ca/ca.crt\"") {
		t.Fatalf("verify=true CA config unexpected: %s", cfg)
	}
}

func TestConfig(t *testing.T) {
	for _, mode := range []string{"redirect", "proxy", "disabled"} {
		var s Spec
		s.Domains = []string{"example.com"}
		s.Server.Address = "frps.example.com"
		s.Server.TokenSecret = "auth"
		s.Certificate.SecretName = "web"
		s.HTTP.Mode = mode
		s.WatchNamespaces = []string{"apps"}
		if s.validate("frp-system") == nil {
			t.Fatal("scope bypass")
		}
		if err := s.validate("*"); err != nil {
			t.Fatal(err)
		}
		cfg := s.config("demo", s.Domains[0])
		if bin := os.Getenv("FRP_TEST_BIN_DIR"); bin != "" {
			dir := t.TempDir()
			cfg = strings.ReplaceAll(cfg, "/etc/frp/auth/token", filepath.Join(dir, "token"))
			path := filepath.Join(dir, "frpc.toml")
			if err := os.WriteFile(filepath.Join(dir, "token"), []byte("test"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
				t.Fatal(err)
			}
			if out, e := exec.Command(filepath.Join(bin, "frpc"), "verify", "-c", path).CombinedOutput(); e != nil {
				t.Fatalf("%s: %s", mode, out)
			}
		}
	}
}
