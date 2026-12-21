package routing

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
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

// Set FRP_TEST_BIN_DIR to a directory holding frps and frpc v0.72.0, with
// helm on PATH, to run the https mode of the chart against a real frps: the
// rendered frpc configuration, the runner script, TLS termination in the
// plugin and certificate hot reload. Everything stays on loopback.
func TestHTTPSTunnelWithRenderedConfig(t *testing.T) {
	for _, mode := range []string{"redirect", "proxy", "disabled"} {
		t.Run(mode, func(t *testing.T) { testWebTunnel(t, mode) })
	}
}

func testWebTunnel(t *testing.T, mode string) {
	frpc, frps := frpTestBinaries(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dir := t.TempDir()
	const zone = "k8s.example.com"
	const serverName = "frps.example.net"
	ca, caKey := newTestCA(t)
	controlCert, controlKey := issueTestCertificate(t, ca, caKey, []string{serverName}, 2)
	writeTestFile(t, filepath.Join(dir, "ca.crt"), string(pemBlock("CERTIFICATE", ca.Raw)))
	writeTestFile(t, filepath.Join(dir, "server.crt"), controlCert)
	writeTestFile(t, filepath.Join(dir, "server.key"), controlKey)
	webCA, webCAKey := newTestCA(t)
	webCert, webKey := issueTestCertificate(t, webCA, webCAKey, []string{"*." + zone}, 3)
	certificateFile, keyFile := filepath.Join(dir, "web.crt"), filepath.Join(dir, "web.key")
	writeTestFile(t, certificateFile, webCert)
	writeTestFile(t, keyFile, webKey)

	token := hex.EncodeToString(randomBytes(32))
	creds := filepath.Join(dir, "credentials")
	if err := os.Mkdir(creds, 0700); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(creds, "frp-token")
	writeTestFile(t, tokenFile, token+"\n")

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	p := NewProxy(logger)
	backend := func(label string) string {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprintf(w, "%s %s %s %s", label, r.Host, r.URL.RequestURI(), r.Header.Get("X-Forwarded-Proto"))
		}))
		t.Cleanup(s.Close)
		return strings.TrimPrefix(s.URL, "http://")
	}
	a, b := backend("a"), backend("b")
	const demo, api = "demo." + zone, "api." + zone
	p.Update(&Table{byHost: map[string][]route{
		demo: {{path: "/v1", backend: a}, {path: "/", backend: b}},
		api:  {{path: "/", backend: a}},
	}})
	data := httptest.NewServer(p)
	t.Cleanup(data.Close)
	dataPort := data.Listener.Addr().(*net.TCPAddr).Port
	serverPort, vhostPort, adminPort := freeLoopbackPort(t), freeLoopbackPort(t), freeLoopbackPort(t)
	for vhostPort == serverPort || adminPort == serverPort || adminPort == vhostPort {
		vhostPort, adminPort = freeLoopbackPort(t), freeLoopbackPort(t)
	}

	plain := httptest.NewServer(p.PlainHTTP(mode == "redirect"))
	t.Cleanup(plain.Close)
	httpPort := freeLoopbackPort(t)
	for httpPort == serverPort || httpPort == adminPort || httpPort == vhostPort {
		httpPort = freeLoopbackPort(t)
	}
	serverConfig := filepath.Join(dir, "frps.toml")
	writeTestFile(t, serverConfig, fmt.Sprintf(`
bindAddr = "127.0.0.1"
bindPort = %d
proxyBindAddr = "127.0.0.1"
auth.method = "token"
auth.token = %q
auth.additionalScopes = ["HeartBeats", "NewWorkConns"]
transport.tls.force = true
transport.tls.certFile = %q
transport.tls.keyFile = %q
vhostHTTPSPort = %d
vhostHTTPPort = %d
`, serverPort, token, filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key"), vhostPort, httpPort))

	root := filepath.Join("..", "..")
	render := func(template string) map[string]string {
		t.Helper()
		out, err := exec.CommandContext(ctx, "helm", "template", "frp-ingress", filepath.Join(root, "deploy", "chart"),
			"--namespace", "frp-system", "--set-string", "image.repository=example.com/test/controller",
			"--set-string", "domainSuffix="+zone, "--set", "watchNamespaces={demo}",
			"--set-string", "frp.serverAddr=127.0.0.1", "--set", "frp.serverPort="+strconv.Itoa(serverPort),
			"--set-string", "frp.tls.serverName="+serverName, "--set-string", "frp.tls.caSecretName=frp-test-ca",
			"--set-string", "http.mode="+mode, "--show-only", template).CombinedOutput()
		if err != nil {
			t.Fatalf("render %s: %v: %s", template, err, out)
		}
		var cm struct{ Data map[string]string }
		if err := yaml.Unmarshal(out, &cm); err != nil || len(cm.Data) == 0 {
			t.Fatalf("missing data in %s: %v: %s", template, err, out)
		}
		return cm.Data
	}
	podConfig := filepath.Join(dir, "frpc-pod.toml")
	if strings.Contains(render("templates/configmap.yaml")["frpc.toml"], `type = "http"`) != (mode != "disabled") {
		t.Fatal("wrong HTTP registration")
	}
	writeTestFile(t, podConfig, strings.NewReplacer(
		"localPort = 8082", fmt.Sprintf("localPort = %d", plain.Listener.Addr().(*net.TCPAddr).Port),
		`"/etc/frp/auth/token"`, strconv.Quote(tokenFile),
		`"/etc/frp/ca/ca.crt"`, strconv.Quote(filepath.Join(dir, "ca.crt")),
		`localAddr = "127.0.0.1:8080"`, fmt.Sprintf(`localAddr = "127.0.0.1:%d"`, dataPort),
		`webServer.port = 7400`, fmt.Sprintf("webServer.port = %d", adminPort),
		`"/etc/frp/tls/tls.crt"`, strconv.Quote(certificateFile),
		`"/etc/frp/tls/tls.key"`, strconv.Quote(keyFile),
	).Replace(render("templates/configmap.yaml")["frpc.toml"]))
	runner := filepath.Join(dir, "run-frpc.sh")
	writeTestFile(t, runner, strings.NewReplacer(
		"/usr/bin/frpc", frpc,
		"/etc/frp/config/frpc.toml", podConfig,
		"/etc/frp/tls/tls.crt", certificateFile,
		"/etc/frp/tls/tls.key", keyFile,
		"http://127.0.0.1:7400/api/reload", fmt.Sprintf("http://127.0.0.1:%d/api/reload", adminPort),
	).Replace(render("templates/frpc-runner.yaml")["run-frpc.sh"]))

	// The runner calls wget, which frpc's Alpine image provides. Where the
	// test host lacks it, offer curl with the same exit status semantics.
	env := append(os.Environ(), "http_proxy=")
	if _, err := exec.LookPath("wget"); err != nil {
		bin := filepath.Join(dir, "bin")
		if err := os.Mkdir(bin, 0700); err != nil {
			t.Fatal(err)
		}
		shim := filepath.Join(bin, "wget")
		writeTestFile(t, shim, "#!/bin/sh\nfor url; do :; done\nexec curl -fsS -m 5 -o /dev/null \"$url\"\n")
		if err := os.Chmod(shim, 0700); err != nil {
			t.Fatal(err)
		}
		env = append(env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	for _, spec := range [][2]string{{frps, serverConfig}, {frpc, podConfig}} {
		out, err := exec.CommandContext(ctx, spec[0], "verify", "-c", spec[1]).CombinedOutput()
		if err != nil {
			t.Fatalf("frp verify %s: %v: %s", filepath.Base(spec[1]), err, out)
		}
	}
	startFRP(t, ctx, dir, "server", frps, serverConfig, env)
	startRunner := func(name string) func() {
		return startCommand(t, ctx, dir, name, append(env, "FRP_CERT_CHECK_INTERVAL=1"), "/bin/sh", runner)
	}
	stopRunner := startRunner("runner")

	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(string(pemBlock("CERTIFICATE", webCA.Raw)))) {
		t.Fatal("invalid test web CA")
	}
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{
		// Connect to frps while keeping the published host as SNI and subject.
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, fmt.Sprintf("127.0.0.1:%d", vhostPort))
		},
		TLSClientConfig:       &tls.Config{RootCAs: roots},
		ResponseHeaderTimeout: 2 * time.Second,
	}}
	t.Cleanup(client.CloseIdleConnections)
	type reply struct {
		status int
		body   string
		serial int64
		err    string
	}
	request := func(host, hostHeader, path string) reply {
		// A fresh connection per request: an established session keeps the
		// certificate it was negotiated with, like any keep-alive client.
		client.CloseIdleConnections()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+":"+strconv.Itoa(vhostPort)+path, nil)
		if hostHeader != "" {
			req.Host = hostHeader
		}
		res, err := client.Do(req)
		if err != nil {
			return reply{err: err.Error()}
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		serial := int64(-1)
		if len(res.TLS.PeerCertificates) > 0 {
			serial = res.TLS.PeerCertificates[0].SerialNumber.Int64()
		}
		return reply{status: res.StatusCode, body: string(body), serial: serial}
	}
	expect := func(host, path string, status int, body string) {
		t.Helper()
		deadline := time.NewTimer(8 * time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(80 * time.Millisecond)
		defer tick.Stop()
		for {
			got := request(host, "", path)
			if got.status == status && (body == "" || got.body == body) {
				return
			}
			select {
			case <-deadline.C:
				t.Fatalf("%s%s got %d %q (%s), want %d %q", host, path, got.status, got.body, got.err, status, body)
			case <-tick.C:
			}
		}
	}

	// The client sends the Host header with the port of this test listener; the
	// tunnel passes it through unchanged, as a browser's port-less Host would be.
	withPort := func(host string) string { return fmt.Sprintf("%s:%d", host, vhostPort) }
	expect(demo, "/v1?q=1", 200, "a "+withPort(demo)+" /v1?q=1 https")
	expect(demo, "/v10", 200, "b "+withPort(demo)+" /v10 https")
	expect(api, "/", 200, "a "+withPort(api)+" / https")
	expect("unknown."+zone, "/", 404, "")
	if mode != "disabled" {
		client := &http.Client{Transport: &http.Transport{}, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		defer client.CloseIdleConnections()
		const path = "/v1/test?q=a%2Fb&x=1"
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d%s", httpPort, path), nil)
		req.Host = demo
		req.Header.Set("X-Forwarded-Proto", "https")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if mode == "redirect" {
			if resp.StatusCode != 308 || resp.Header.Get("Location") != "https://"+demo+path {
				t.Fatalf("unexpected redirect: %d %s", resp.StatusCode, resp.Header.Get("Location"))
			}
		} else if resp.StatusCode != 200 || string(body) != "a "+demo+" "+path+" http" {
			t.Fatalf("unexpected proxy: %d %q", resp.StatusCode, body)
		}
	}
	// The plugin rejects a Host header that differs from the TLS name.
	if got := request(demo, api, "/"); got.status != http.StatusMisdirectedRequest {
		t.Fatalf("SNI %s with Host %s got %d, want %d", demo, api, got.status, http.StatusMisdirectedRequest)
	}

	// Change/delete the Ingress snapshot without touching frps or frpc.
	p.Update(&Table{byHost: map[string][]route{demo: {{path: "/", backend: b}}}})
	expect(demo, "/v1", 200, "b "+withPort(demo)+" /v1 https")
	expect(api, "/", 404, "")

	// Rotate the certificate under the running frpc. The runner notices the
	// new files, frpc reloads, and every request keeps succeeding.
	first := request(demo, "", "/").serial
	nextCert, nextKey := issueTestCertificate(t, webCA, webCAKey, []string{"*." + zone}, 4)
	writeTestFile(t, certificateFile, nextCert)
	writeTestFile(t, keyFile, nextKey)
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := request(demo, "", "/")
		if got.status != 200 {
			t.Fatalf("during certificate rotation got %d %q (%s)", got.status, got.body, got.err)
		}
		if got.serial != first {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("frpc still serves certificate %d after rotation", first)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Stopping the runner must stop frpc promptly, and a new one takes over.
	stopped := time.Now()
	stopRunner()
	if elapsed := time.Since(stopped); elapsed > 5*time.Second {
		t.Fatalf("runner took %s to stop", elapsed)
	}
	stopRunner = startRunner("runner-restart")
	expect(demo, "/", 200, "b "+withPort(demo)+" / https")
	stopRunner()
}
