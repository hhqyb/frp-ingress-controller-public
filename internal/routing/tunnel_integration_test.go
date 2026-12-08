package routing

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"sigs.k8s.io/yaml"
)

// Set FRP_TEST_BIN_DIR to a directory holding frps and frpc v0.72.0, with
// helm on PATH, to exercise the actual rendered chart and visitor config.
// All listeners and requests in these tests stay on loopback.
func TestSTCPTunnelWithRenderedConfigs(t *testing.T) {
	frpc, frps := frpTestBinaries(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dir := t.TempDir()
	const serverName = "frps.example.com"
	ca, cert, key := testCertificates(t, dir, serverName)
	token, secret := hex.EncodeToString(randomBytes(32)), hex.EncodeToString(randomBytes(32))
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
			_, _ = fmt.Fprintf(w, "%s %s %s", label, r.Host, r.URL.RequestURI())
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
	serverPort, visitorPort := freeLoopbackPort(t), freeLoopbackPort(t)
	for visitorPort == serverPort {
		visitorPort = freeLoopbackPort(t)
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
`, serverPort, token, cert, key))
	root := filepath.Join("..", "..")
	rendered, err := exec.CommandContext(ctx, "helm", "template", "frp-ingress", filepath.Join(root, "deploy", "chart"),
		"--namespace", "frp-system", "--set-string", "image.repository=example.com/test/controller",
		"--set", "frp.mode=stcp", "--set-string", "domainSuffix=k8s.example.com", "--set", "watchNamespaces={demo}",
		"--set-string", "frp.user=example-ingress", // the visitor template's user
		"--set-string", "frp.serverAddr=127.0.0.1", "--set", "frp.serverPort="+strconv.Itoa(serverPort),
		"--set-string", "frp.tls.serverName="+serverName, "--set-string", "frp.tls.caSecretName=frp-test-ca",
		"--show-only", "templates/configmap.yaml").CombinedOutput()
	if err != nil {
		t.Fatalf("render frpc config: %v: %s", err, rendered)
	}
	var cm struct{ Data map[string]string }
	if err := yaml.Unmarshal(rendered, &cm); err != nil || cm.Data["frpc.toml"] == "" {
		t.Fatalf("missing frpc TOML in ConfigMap: %v", err)
	}
	podConfig := filepath.Join(dir, "frpc-pod.toml")
	writeTestFile(t, podConfig, strings.NewReplacer(
		`"/etc/frp/auth/token"`, strconv.Quote(tokenFile),
		`"/etc/frp/ca/ca.crt"`, strconv.Quote(ca),
		"localPort = 8080", fmt.Sprintf("localPort = %d", dataPort),
	).Replace(cm.Data["frpc.toml"]))
	visitorTemplate, err := os.ReadFile(filepath.Join(root, "deploy", "edge", "stcp", "visitor", "frpc-visitor.toml"))
	if err != nil {
		t.Fatal(err)
	}
	visitorConfig := filepath.Join(dir, "frpc-visitor.toml")
	writeTestFile(t, visitorConfig, strings.NewReplacer(
		"serverPort = 7000", fmt.Sprintf("serverPort = %d", serverPort),
		"bindPort = 18080", fmt.Sprintf("bindPort = %d", visitorPort),
		`# transport.tls.trustedCaFile = "/etc/frp-ingress/ca.crt"`, "transport.tls.trustedCaFile = "+strconv.Quote(ca),
	).Replace(string(visitorTemplate)))
	env := append(os.Environ(), "FRP_STCP_KEY="+secret, "CREDENTIALS_DIRECTORY="+creds, "http_proxy=")
	for _, spec := range [][2]string{{frps, serverConfig}, {frpc, podConfig}, {frpc, visitorConfig}} {
		cmd := exec.CommandContext(ctx, spec[0], "verify", "-c", spec[1])
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("frp verify %s: %v: %s", filepath.Base(spec[1]), err, out)
		}
	}
	startFRP(t, ctx, dir, "server", frps, serverConfig, env)
	stopPod := startFRP(t, ctx, dir, "pod", frpc, podConfig, env)
	startFRP(t, ctx, dir, "visitor", frpc, visitorConfig, env)

	client := &http.Client{Timeout: time.Second}
	defer client.CloseIdleConnections()
	visitorURL := fmt.Sprintf("http://127.0.0.1:%d", visitorPort)
	request := func(host, path string) (int, string) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, visitorURL+path, nil)
		req.Host = host
		res, err := client.Do(req)
		if err != nil {
			return 0, err.Error()
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body)
	}
	expect := func(host, path string, status int, body string) {
		t.Helper()
		deadline := time.NewTimer(8 * time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(80 * time.Millisecond)
		defer tick.Stop()
		for {
			gotStatus, gotBody := request(host, path)
			if gotStatus == status && (body == "" || gotBody == body) {
				return
			}
			select {
			case <-deadline.C:
				t.Fatalf("%s%s got %d %q, want %d %q", host, path, gotStatus, gotBody, status, body)
			case <-tick.C:
			}
		}
	}
	expect(demo, "/v1?q=1", 200, "a "+demo+" /v1?q=1")
	expect(demo, "/v10", 200, "b "+demo+" /v10")
	expect(api, "/", 200, "a "+api+" /")
	expect("unknown."+zone, "/", 404, "")

	// Change/delete the Ingress snapshot without reloading either frpc.
	p.Update(&Table{byHost: map[string][]route{demo: {{path: "/", backend: b}}}})
	expect(demo, "/v1", 200, "b "+demo+" /v1")
	expect(api, "/", 404, "")

	stopPod()
	client.CloseIdleConnections()
	startFRP(t, ctx, dir, "pod-restart", frpc, podConfig, env)
	expect(demo, "/", 200, "b "+demo+" /")
}

// frpTestBinaries returns frpc and frps 0.72.0 from FRP_TEST_BIN_DIR, or skips.
func frpTestBinaries(t *testing.T) (frpc, frps string) {
	t.Helper()
	binDir := os.Getenv("FRP_TEST_BIN_DIR")
	if binDir == "" {
		t.Skip("set FRP_TEST_BIN_DIR to run the FRP integration test")
	}
	frpc, frps = filepath.Join(binDir, "frpc"), filepath.Join(binDir, "frps")
	for _, bin := range []string{frpc, frps} {
		out, err := exec.Command(bin, "--version").CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != "0.72.0" {
			t.Fatalf("need FRP 0.72.0 at %s: %v: %s", bin, err, out)
		}
	}
	return
}

func pemBlock(blockType string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
}

func startFRP(t *testing.T, ctx context.Context, dir, name, bin, config string, env []string) func() {
	t.Helper()
	return startCommand(t, ctx, dir, name, env, bin, "-c", config)
}

// startCommand runs a process with the FRP binaries' environment, logs it to
// dir/name.log and returns a function that stops it.
func startCommand(t *testing.T, ctx context.Context, dir, name string, env []string, command string, args ...string) func() {
	t.Helper()
	filename := filepath.Join(dir, name+".log")
	logFile, err := os.Create(filename)
	if err != nil {
		t.Fatal(err)
	}
	child, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(child, command, args...)
	cmd.Env, cmd.Dir = env, dir
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		cancel()
		logFile.Close()
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); _ = logFile.Close(); close(done) }()
	// Mirror kubelet termination: SIGTERM first, kill only if it hangs.
	var once sync.Once
	stop := func() {
		once.Do(func() {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				cancel()
				<-done
			}
		})
	}
	t.Cleanup(func() {
		stop()
		if t.Failed() {
			out, _ := os.ReadFile(filename)
			t.Logf("%s log:\n%s", name, out)
		}
	})
	return stop
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func writeTestFile(t *testing.T, filename, contents string) {
	t.Helper()
	if err := os.WriteFile(filename, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func randomBytes(size int) []byte {
	buf := make([]byte, size)
	_, _ = rand.Read(buf)
	return buf
}

func testCertificates(t *testing.T, dir, serverName string) (caPath, certPath, keyPath string) {
	t.Helper()
	ca, caKey := newTestCA(t)
	certPEM, keyPEM := issueTestCertificate(t, ca, caKey, []string{serverName}, 2)
	caPath, certPath, keyPath = filepath.Join(dir, "ca.crt"), filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key")
	writeTestFile(t, caPath, string(pemBlock("CERTIFICATE", ca.Raw)))
	writeTestFile(t, certPath, certPEM)
	writeTestFile(t, keyPath, keyPEM)
	return
}

// newTestCA returns a self-signed ed25519 certificate authority valid for the
// duration of a test run.
func newTestCA(t *testing.T) (*x509.Certificate, crypto.Signer) {
	t.Helper()
	now := time.Now()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "FRP Test CA"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return ca, key
}

// issueTestCertificate signs a fresh leaf key pair with ca and returns it in
// the TLS format FRP and HTTPS servers read.
func issueTestCertificate(t *testing.T, ca *x509.Certificate, caKey crypto.Signer, dnsNames []string, serial int64) (certPEM, keyPEM string) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(serial), DNSNames: dnsNames, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, ca, pub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDer, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pemBlock("CERTIFICATE", der)), string(pemBlock("PRIVATE KEY", keyDer))
}
