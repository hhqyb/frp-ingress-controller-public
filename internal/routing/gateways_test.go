package routing

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/yaml"
)

func gatewayChart(t *testing.T, invalid bool, flags ...string) map[string]string {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not installed")
	}
	args := []string{"template", "demo", "../../deploy/chart", "-f", "../../examples/gateways.yaml"}
	out, err := exec.Command("helm", append(args, flags...)...).CombinedOutput()
	if invalid {
		if err == nil {
			t.Fatalf("accepted invalid values: %v", flags)
		}
		return nil
	}
	if err != nil {
		t.Fatalf("helm: %v: %s", err, out)
	}
	docs := map[string]string{}
	for _, doc := range strings.Split(string(out), "---\n") {
		if strings.TrimSpace(doc) == "" {
			continue
		}
		var obj struct {
			Kind     string
			Metadata struct{ Name string }
		}
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			t.Fatal(err)
		}
		k := obj.Kind + "/" + obj.Metadata.Name
		if obj.Kind == "" || docs[k] != "" {
			t.Fatalf("missing kind or duplicate %s", k)
		}
		docs[k] = doc
	}
	return docs
}

func TestGatewayChart(t *testing.T) {
	docs := gatewayChart(t, false, "--set", "gateways[1].serverAddr=frps.example.com")
	for _, g := range []string{"east", "west"} {
		d := docs["Deployment/demo-"+g]
		cm := docs["ConfigMap/demo-"+g+"-client"]
		cert := docs["Certificate/demo-"+g+"-web-tls"]
		if !strings.Contains(d, "serviceAccountName: demo\n") || !strings.Contains(d, g+"-auth") || !strings.Contains(d, g+"-web-tls") || !strings.Contains(cm, `name = "gw-`+g+`"`) || !strings.Contains(cert, "dns-"+g) {
			t.Fatal("missing gateway resources", g)
		}
		if strings.Contains(cm, `type = "http"`) != (g == "east") || strings.Contains(d, "east-control-ca") != (g == "east") {
			t.Fatal("gateway settings leaked", g)
		}
	}
	for _, setting := range []string{"gateways[1].name=east", "gateways[1].domainSuffix=example.com", "gateways[1].domainSuffix=sub.example.com", "gateways[1].certificate.secretName=east-web-tls", "gateways[1].http.mode=other", "frp.mode=stcp", "domainSuffix=example.org", "gateways[0].existingSecret="} {
		gatewayChart(t, true, "--set", setting)
	}
}

// Two clients, one shared backend, either one server or two with different tokens.
func TestGatewaysTunnelWithRenderedConfig(t *testing.T) {
	t.Run("shared-frps", func(t *testing.T) { testGateways(t, false) })
	t.Run("independent-frps", func(t *testing.T) { testGateways(t, true) })
}

func testGateways(t *testing.T, independent bool) {
	frpc, frps := frpTestBinaries(t)
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ca, cert, key := testCertificates(t, dir, "control.example.test")
	token := fmt.Sprintf("%x", randomBytes(32))
	tokenFile := filepath.Join(dir, "token")
	writeTestFile(t, tokenFile, token)
	control, web := freeLoopbackPort(t), freeLoopbackPort(t)
	for control == web {
		web = freeLoopbackPort(t)
	}
	server := filepath.Join(dir, "server.toml")
	writeTestFile(t, server, fmt.Sprintf(`bindAddr="127.0.0.1"
proxyBindAddr="127.0.0.1"
bindPort=%d
vhostHTTPSPort=%d
auth.token=%q
auth.additionalScopes=["HeartBeats","NewWorkConns"]
transport.tls.force=true
transport.tls.certFile=%q
transport.tls.keyFile=%q
`, control, web, token, cert, key))
	env := append(os.Environ(), "http_proxy=")
	startFRP(t, ctx, dir, "server", frps, server, env)
	ports := []int{web, web}
	flags := []string{"--set", "gateways[0].http.mode=disabled", "--set", "gateways[1].tls.caSecretName=west-ca"}
	if independent {
		ports[1] = freeLoopbackPort(t)
	} else {
		flags = append(flags, "--set", "gateways[1].serverAddr=frps.example.com")
	}
	docs := gatewayChart(t, false, flags...)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, r.Host) }))
	defer backend.Close()
	roots := x509.NewCertPool()
	webCA, signer := newTestCA(t)
	roots.AddCert(webCA)
	for i, g := range []string{"east", "west"} {
		suffix := []string{"example.com", "example.net"}[i]
		crt, priv := issueTestCertificate(t, webCA, signer, []string{"*." + suffix}, int64(10+i))
		crtFile, keyFile := filepath.Join(dir, g+".crt"), filepath.Join(dir, g+".key")
		writeTestFile(t, crtFile, crt)
		writeTestFile(t, keyFile, priv)
		p := NewProxy(slog.New(slog.NewTextHandler(io.Discard, nil)))
		p.Update(&Table{byHost: map[string][]route{"app." + suffix: {{path: "/", backend: strings.TrimPrefix(backend.URL, "http://")}}}})
		data := httptest.NewServer(p)
		defer data.Close()
		var cm struct{ Data map[string]string }
		if err := yaml.Unmarshal([]byte(docs["ConfigMap/demo-"+g+"-client"]), &cm); err != nil {
			t.Fatal(err)
		}
		addr := "frps.example.com"
		if i == 1 && independent {
			addr = "frps.example.net"
			other := freeLoopbackPort(t)
			for other == control || other == web || other == ports[1] {
				other = freeLoopbackPort(t)
			}
			second := filepath.Join(dir, "second.toml")
			config, err := os.ReadFile(server)
			if err != nil {
				t.Fatal(err)
			}
			tokenFile = filepath.Join(dir, "west-token")
			next := fmt.Sprintf("%x", randomBytes(32))
			writeTestFile(t, tokenFile, next)
			writeTestFile(t, second, strings.NewReplacer("bindPort="+strconv.Itoa(control), "bindPort="+strconv.Itoa(other), "vhostHTTPSPort="+strconv.Itoa(web), "vhostHTTPSPort="+strconv.Itoa(ports[1]), token, next).Replace(string(config)))
			startFRP(t, ctx, dir, "server-west", frps, second, env)
			control = other
		}
		cfg := strings.NewReplacer(
			`serverAddr = "`+addr+`"`, `serverAddr = "127.0.0.1"`,
			`transport.tls.serverName = "frps.`+suffix+`"`, `transport.tls.serverName = "control.example.test"`,
			"serverPort = 7000", "serverPort = "+strconv.Itoa(control),
			"/etc/frp/auth/token", tokenFile, "/etc/frp/ca/ca.crt", ca,
			"/etc/frp/tls/tls.crt", crtFile, "/etc/frp/tls/tls.key", keyFile,
			"127.0.0.1:8080", data.Listener.Addr().String(), "webServer.port = 7400", "webServer.port = 0",
		).Replace(cm.Data["frpc.toml"])
		if !strings.Contains(cfg, `serverAddr = "127.0.0.1"`) {
			t.Fatal("test must remain on loopback")
		}
		path := filepath.Join(dir, g+".toml")
		writeTestFile(t, path, cfg)
		startFRP(t, ctx, dir, g, frpc, path, env)
	}
	for i, host := range []string{"app.example.com", "app.example.net"} {
		client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: host}}}
		defer client.CloseIdleConnections()
		deadline := time.Now().Add(10 * time.Second)
		for {
			req, _ := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("https://127.0.0.1:%d/", ports[i]), nil)
			req.Host = host
			resp, err := client.Do(req)
			if err == nil {
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != 200 || string(body) != host || resp.TLS.PeerCertificates[0].SerialNumber.Int64() != int64(10+i) {
					t.Fatalf("wrong route or certificate: %s %s", host, body)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatal(err)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
}
