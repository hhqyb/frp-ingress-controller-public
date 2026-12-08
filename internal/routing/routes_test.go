package routing

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const zone = "k8s.example.com"

func class() *networkingv1.IngressClass {
	return &networkingv1.IngressClass{ObjectMeta: metav1.ObjectMeta{Name: "frp"}, Spec: networkingv1.IngressClassSpec{Controller: ControllerName}}
}

func path(p string, kind networkingv1.PathType, backend string) networkingv1.HTTPIngressPath {
	return networkingv1.HTTPIngressPath{
		Path: p, PathType: &kind, Backend: networkingv1.IngressBackend{
			Service: &networkingv1.IngressServiceBackend{Name: backend, Port: networkingv1.ServiceBackendPort{Name: "http"}},
		},
	}
}

func ingress(ns, name, host string, paths ...networkingv1.HTTPIngressPath) *networkingv1.Ingress {
	return &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Spec: networkingv1.IngressSpec{
		IngressClassName: new("frp"), Rules: []networkingv1.IngressRule{{Host: host, IngressRuleValue: networkingv1.IngressRuleValue{
			HTTP: &networkingv1.HTTPIngressRuleValue{Paths: paths},
		}}},
	}}
}

func service(ns, name, ip string, port int32) *corev1.Service {
	return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Spec: corev1.ServiceSpec{
		ClusterIP: ip, Ports: []corev1.ServicePort{{Name: "http", Port: port, Protocol: corev1.ProtocolTCP}},
	}}
}

func TestCompileAndMatch(t *testing.T) {
	const host = "demo." + zone
	services := []*corev1.Service{service("app", "root", "10.2.0.1", 80), service("app", "pref", "10.2.0.2", 8080), service("app", "exact", "10.2.0.3", 80)}
	plain := ingress("app", "demo", host, path("/", networkingv1.PathTypePrefix, "root"),
		path("/api/", networkingv1.PathTypePrefix, "pref"), path("/api", networkingv1.PathTypeExact, "exact"),
		path("/api/v2", networkingv1.PathTypeImplementationSpecific, "pref"))
	wild := ingress("app", "wild", "*."+zone, path("/", networkingv1.PathTypePrefix, "pref"))
	specific := ingress("app", "specific", "only."+zone, path("/specific", networkingv1.PathTypeExact, "root"))
	table, issues := Compile([]*networkingv1.Ingress{plain, wild, specific}, services, class(), "frp", zone)
	if len(issues) != 0 || table.Count() != 6 {
		t.Fatalf("unexpected table: count=%d issues=%v", table.Count(), issues)
	}
	for _, tt := range []struct{ host, p, address string }{
		{host, "/", "10.2.0.1:80"}, {host, "/api", "10.2.0.3:80"}, {host, "/api/", "10.2.0.2:8080"},
		{host, "/api/v2", "10.2.0.2:8080"}, {host, "/apix", "10.2.0.1:80"}, {host, "/API", "10.2.0.1:80"},
		{"shop." + zone, "/", "10.2.0.2:8080"}, {"a.shop." + zone, "/", ""}, {zone, "/", ""},
		{"only." + zone, "/", ""}, {"evil-example.com", "/", ""},
	} {
		got, found := table.match(tt.host, tt.p)
		if got.backend != tt.address || found != (tt.address != "") {
			t.Errorf("%s%s: got %q (%t), want %q", tt.host, tt.p, got.backend, found, tt.address)
		}
	}
}

func TestUnavailableRoutesDoNotFallThrough(t *testing.T) {
	const host = "shop." + zone
	root := ingress("app", "root", host, path("/", networkingv1.PathTypePrefix, "app"))
	bad := ingress("app", "blocked", host, path("/blocked", networkingv1.PathTypePrefix, "nope"))
	dup1 := ingress("app", "duplicate1", host, path("/conflict/", networkingv1.PathTypePrefix, "app"))
	dup2 := ingress("other", "duplicate2", host, path("/conflict", networkingv1.PathTypePrefix, "app"))
	tls := ingress("app", "tls", host, path("/tls", networkingv1.PathTypePrefix, "app"))
	tls.Spec.TLS = []networkingv1.IngressTLS{{Hosts: []string{host}, SecretName: "example"}}
	out := ingress("app", "out-of-zone", "evil"+zone, path("/", networkingv1.PathTypePrefix, "app"))
	other := ingress("app", "other-class", "ignored."+zone, path("/", networkingv1.PathTypePrefix, "app"))
	other.Spec.IngressClassName = new("nginx")
	ingresses := []*networkingv1.Ingress{dup2, tls, other, root, bad, dup1, out}
	services := []*corev1.Service{service("app", "app", "10.2.0.1", 80), service("other", "app", "10.2.0.2", 80)}
	table, issues := Compile(ingresses, services, class(), "frp", zone)
	if table.Count() != 4 || len(issues) != 4 {
		t.Fatalf("unexpected table: count=%d issues=%v", table.Count(), issues)
	}
	for _, p := range []string{"/blocked/x", "/tls", "/conflict"} {
		if r, found := table.match(host, p); !found || r.backend != "" {
			t.Errorf("%s: expected a blocked match, got %+v (%t)", p, r, found)
		}
	}
	wrong := class()
	wrong.Spec.Controller = "other.example/controller"
	for _, cls := range []*networkingv1.IngressClass{nil, wrong} {
		if table, _ := Compile(ingresses, services, cls, "frp", zone); table.Count() != 0 {
			t.Fatal("an unowned IngressClass must not get routes")
		}
	}
}

func TestServiceAddress(t *testing.T) {
	svc := service("app", "app", "fd00::10", 8080)
	svc.Spec.Ports = append([]corev1.ServicePort{{Name: "udp", Port: 8080, Protocol: corev1.ProtocolUDP}}, svc.Spec.Ports...)
	services := map[string]*corev1.Service{"app/app": svc}
	backend := &networkingv1.IngressServiceBackend{Name: "app", Port: networkingv1.ServiceBackendPort{Number: 8080}}
	if addr, err := serviceAddress(services, "app", backend); err != nil || addr != "[fd00::10]:8080" {
		t.Fatalf("got %q (%v)", addr, err)
	}
	if _, err := serviceAddress(services, "other", backend); err == nil {
		t.Fatal("allowed backend in a different namespace")
	}
	for _, ip := range []string{"None", "127.0.0.1", "169.254.169.254", "::1", "224.0.1.1"} {
		svc.Spec.ClusterIP = ip
		if _, err := serviceAddress(services, "app", backend); err == nil {
			t.Errorf("accepted non-unicast or local address %s", ip)
		}
	}
	svc.Spec.ClusterIP, svc.Spec.Type = "10.2.0.1", corev1.ServiceTypeExternalName
	if _, err := serviceAddress(services, "app", backend); err == nil || !strings.Contains(err.Error(), "ExternalName") {
		t.Fatalf("got %v for ExternalName", err)
	}
}
