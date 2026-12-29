// Package gateway manages namespaced FRP data planes, one per DNS suffix.
package gateway

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"frp-ingress-controller/internal/routing"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

type Spec struct {
	Server struct {
		Address, TokenSecret string
		Port                 int
		TLS                  struct {
			Verify                   *bool
			ServerName, CASecretName string
		}
	}
	Domains            []string
	HTTP               struct{ Mode string }
	Certificate        struct{ ClusterIssuer, SecretName string }
	WatchAllNamespaces bool
	WatchNamespaces    []string
}

// verify defaults to true so omitting tls keeps certificate verification.
func verifyEnabled(v *bool) bool { return v == nil || *v }

func (s *Spec) validate(scope string) error {
	v := &s.Server
	if v.Port == 0 {
		v.Port = 7000
	}
	if s.HTTP.Mode == "" {
		s.HTTP.Mode = "redirect"
	}
	if v.TLS.ServerName == "" {
		v.TLS.ServerName = v.Address
	}
	if !verifyEnabled(v.TLS.Verify) && v.TLS.CASecretName != "" {
		return fmt.Errorf("caSecretName requires server.tls.verify=true")
	}
	for _, host := range []string{v.Address, v.TLS.ServerName} {
		if net.ParseIP(host) == nil && len(validation.IsDNS1123Subdomain(host)) > 0 {
			return fmt.Errorf("invalid server address or TLS name")
		}
	}
	c := s.Certificate
	if (c.ClusterIssuer == "") == (c.SecretName == "") {
		return fmt.Errorf("choose clusterIssuer or secretName")
	}
	for _, name := range []string{v.TokenSecret, v.TLS.CASecretName, c.ClusterIssuer, c.SecretName} {
		if name != "" && len(validation.IsDNS1123Subdomain(name)) > 0 {
			return fmt.Errorf("invalid Secret or issuer name")
		}
	}
	if v.TokenSecret == "" || v.Port < 1 || v.Port > 65535 || !slices.Contains([]string{"redirect", "proxy", "disabled"}, s.HTTP.Mode) {
		return fmt.Errorf("invalid tokenSecret, port or HTTP mode")
	}
	if len(s.Domains) == 0 {
		return fmt.Errorf("domains required")
	}
	for i, d := range s.Domains {
		if !routing.ValidDomainSuffix(d) || len(d) > 251 || overlaps(d, s.Domains[:i]) {
			return fmt.Errorf("invalid or overlapping domain: %s", d)
		}
	}
	if s.WatchAllNamespaces && len(s.WatchNamespaces) > 0 {
		return fmt.Errorf("choose one namespace scope")
	}
	if !s.WatchAllNamespaces && len(s.WatchNamespaces) == 0 {
		if scope == "*" {
			s.WatchAllNamespaces = true
		} else {
			s.WatchNamespaces = strings.Split(scope, ",")
		}
	}
	if s.WatchAllNamespaces && scope != "*" {
		return fmt.Errorf("cluster-wide access not granted")
	}
	for _, ns := range s.WatchNamespaces {
		if len(validation.IsDNS1123Label(ns)) != 0 || (scope != "*" && !slices.Contains(strings.Split(scope, ","), ns)) {
			return fmt.Errorf("namespace not granted: %s", ns)
		}
	}
	return nil
}
func overlaps(d string, domains []string) bool {
	for _, x := range domains {
		if x == d || strings.HasSuffix(x, "."+d) || strings.HasSuffix(d, "."+x) {
			return true
		}
	}
	return false
}
func (s Spec) config(name, domain string) string {
	v := s.Server
	cfg := fmt.Sprintf(`serverAddr = %q
serverPort = %d
clientID = %q
loginFailExit = false
auth.method = "token"
auth.additionalScopes = ["HeartBeats", "NewWorkConns"]
auth.tokenSource.type = "file"
auth.tokenSource.file.path = "/etc/frp/auth/token"
transport.tls.enable = true
transport.tls.useSystemCa = %t
transport.tls.serverName = %q
webServer.addr = "127.0.0.1"
webServer.port = 7400
`, v.Address, v.Port, name, verifyEnabled(v.TLS.Verify), v.TLS.ServerName)
	if verifyEnabled(v.TLS.Verify) && v.TLS.CASecretName != "" {
		cfg += "transport.tls.trustedCaFile = \"/etc/frp/ca/ca.crt\"\n"
	}
	cfg += fmt.Sprintf(`[[proxies]]
name = %q
type = "https"
customDomains = ["*.%s"]
[proxies.plugin]
type = "https2http"
localAddr = "127.0.0.1:8080"
crtPath = "/etc/frp/tls/tls.crt"
keyPath = "/etc/frp/tls/tls.key"
`, name, domain)
	if s.HTTP.Mode != "disabled" {
		cfg += fmt.Sprintf(`[[proxies]]
name = %q
type = "http"
customDomains = ["*.%s"]
localIP = "127.0.0.1"
localPort = 8082
`, name+"-http", domain)
	}
	return cfg
}

func (m *manager) worker(s Spec, name, domain, cert, cfg string) *apps.Deployment {
	d := m.base.DeepCopy()
	d.Name = name
	for _, labels := range []map[string]string{d.Labels, d.Spec.Selector.MatchLabels, d.Spec.Template.Labels} {
		labels["app.kubernetes.io/instance"] = name
	}
	d.Spec.Template.Annotations["checksum/frpc"] = fmt.Sprintf("%x", sha256.Sum256([]byte(cfg)))
	p := &d.Spec.Template.Spec
	ca := s.Server.TLS.CASecretName
	if !verifyEnabled(s.Server.TLS.Verify) {
		ca = ""
	}
	for i := range p.Volumes {
		v := &p.Volumes[i]
		switch v.Name {
		case "frpc-config":
			v.ConfigMap.Name = name
		case "frpc-runner":
			v.ConfigMap.Name = m.runner
		case "web-certificate":
			v.Secret.SecretName = cert
		case "frp-token":
			v.Secret.SecretName = s.Server.TokenSecret
		case "frp-ca":
			v.Secret.SecretName = ca
		}
	}
	if ca == "" {
		p.Volumes = slices.DeleteFunc(p.Volumes, func(v core.Volume) bool { return v.Name == "frp-ca" })
	}
	for i := range p.Containers {
		c := &p.Containers[i]
		if ca == "" {
			c.VolumeMounts = slices.DeleteFunc(c.VolumeMounts, func(v core.VolumeMount) bool { return v.Name == "frp-ca" })
		}
		if c.Name != "controller" {
			continue
		}
		values := map[string]string{"HTTP_MODE": s.HTTP.Mode, "DOMAIN_SUFFIX": domain, "WATCH_NAMESPACES": strings.Join(s.WatchNamespaces, ","), "WATCH_ALL_NAMESPACES": strconv.FormatBool(s.WatchAllNamespaces)}
		for j, e := range c.Env {
			if val, ok := values[e.Name]; ok {
				c.Env[j].Value = val
			}
		}
		c.Env = append(c.Env, core.EnvVar{Name: "FRP_PROXY", Value: name})
	}
	return d
}

var probeClient = &http.Client{Timeout: 800 * time.Millisecond, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// Registered leaves legacy workers unchanged. A running process alone isn't a tunnel.
func Registered(name, mode string) bool {
	if name == "" {
		return true
	}
	r, err := probeClient.Get("http://127.0.0.1:7400/api/status")
	if err != nil {
		return false
	}
	defer r.Body.Close()
	var state map[string][]struct{ Name, Status string }
	if r.StatusCode != 200 || json.NewDecoder(r.Body).Decode(&state) != nil {
		return false
	}
	running := func(kind, id string) bool {
		for _, p := range state[kind] {
			if p.Name == id && p.Status == "running" {
				return true
			}
		}
		return false
	}
	return running("https", name) && (mode == "disabled" || running("http", name+"-http"))
}
