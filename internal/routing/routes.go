package routing

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"unicode"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

const ControllerName = "example.com/frp-ingress-controller"

type route struct {
	path    string
	exact   bool
	backend string // Empty for a conflicting or unavailable backend.
	source  string
}

type Table struct {
	byHost map[string][]route
	count  int
}

func (t *Table) Count() int { return t.count }

func OwnsClass(class *networkingv1.IngressClass, name string) bool {
	return class != nil && class.Name == name && class.Spec.Controller == ControllerName &&
		class.Spec.Parameters == nil && class.DeletionTimestamp == nil
}

func ValidDomainSuffix(s string) bool {
	return strings.Contains(s, ".") && len(validation.IsDNS1123Subdomain(s)) == 0 && net.ParseIP(s) == nil
}

// Compile is a pure rebuild of the routing snapshot. The input cache objects
// are never mutated. An existing route with an unavailable backend keeps its
// match and returns 503 instead of falling through to a broader route.
func Compile(ingresses []*networkingv1.Ingress, services []*corev1.Service, class *networkingv1.IngressClass, className, domainSuffix string) (*Table, []string) {
	table := &Table{byHost: make(map[string][]route)}
	if !OwnsClass(class, className) {
		return table, nil
	}

	byService := make(map[string]*corev1.Service, len(services))
	for _, svc := range services {
		byService[svc.Namespace+"/"+svc.Name] = svc
	}
	var issues []string
	note := func(source, message string) { issues = append(issues, source+": "+message) }
	type key struct {
		host, path string
		exact      bool
	}
	routes := make(map[key]route)
	for _, ing := range ingresses {
		if ing.DeletionTimestamp != nil || ing.Spec.IngressClassName == nil || *ing.Spec.IngressClassName != className {
			continue
		}
		source := ing.Namespace + "/" + ing.Name
		// TLS must be provisioned at the public edge. Never silently ignore a
		// TLS declaration or turn a default backend into a public catch-all.
		unsupported := len(ing.Spec.TLS) != 0 || ing.Spec.DefaultBackend != nil
		if unsupported {
			note(source, "spec.tls and spec.defaultBackend are not supported; configure TLS on the public edge")
		}
		for _, rule := range ing.Spec.Rules {
			host := rule.Host
			if !allowedHost(host, domainSuffix) || rule.HTTP == nil {
				note(source, fmt.Sprintf("ignored rule for host %q: explicit HTTP host below %s required", host, domainSuffix))
				continue
			}
			for _, path := range rule.HTTP.Paths {
				p, exact, ok := ingressPath(path)
				if !ok {
					note(source, fmt.Sprintf("ignored invalid path %q on %s", path.Path, host))
					continue
				}
				r := route{path: p, exact: exact, source: source}
				if !unsupported {
					var err error
					r.backend, err = serviceAddress(byService, ing.Namespace, path.Backend.Service)
					if err != nil {
						note(source, fmt.Sprintf("%s %s: %v", host, p, err))
					}
				}
				k := key{host: host, path: p, exact: exact}
				if prev, exists := routes[k]; exists {
					left, right := prev.source, source
					if left > right {
						left, right = right, left
					}
					note(left, fmt.Sprintf("duplicate %s %s (exact=%t) with %s; route disabled", host, p, exact, right))
					r = route{path: p, exact: exact, source: left}
				}
				routes[k] = r
			}
		}
	}
	for k, r := range routes {
		table.byHost[k.host] = append(table.byHost[k.host], r)
	}
	for host, entry := range table.byHost {
		slices.SortFunc(entry, func(a, b route) int {
			if len(a.path) != len(b.path) {
				return len(b.path) - len(a.path)
			}
			if a.exact != b.exact {
				if a.exact {
					return -1
				}
				return 1
			}
			return strings.Compare(a.path, b.path)
		})
		table.byHost[host] = entry
	}
	table.count = len(routes)
	slices.Sort(issues)
	return table, slices.Compact(issues)
}

// A wildcard denotes exactly one label. The zone apex is not routed.
func allowedHost(host, suffix string) bool {
	base, wildcard := strings.CutPrefix(host, "*.")
	if !ValidDomainSuffix(suffix) || len(validation.IsDNS1123Subdomain(base)) != 0 || net.ParseIP(base) != nil {
		return false
	}
	return strings.HasSuffix(base, "."+suffix) || (wildcard && base == suffix)
}

func hostFromAuthority(authority string) string {
	if strings.Contains(authority, ":") {
		host, port, err := net.SplitHostPort(authority)
		if _, portErr := strconv.ParseUint(port, 10, 16); err != nil || portErr != nil {
			return ""
		}
		authority = host
	}
	host := strings.TrimSuffix(strings.ToLower(authority), ".")
	if len(validation.IsDNS1123Subdomain(host)) != 0 || net.ParseIP(host) != nil {
		return ""
	}
	return host
}

func ingressPath(p networkingv1.HTTPIngressPath) (string, bool, bool) {
	if p.PathType == nil || !validPath(p.Path) || strings.Contains(p.Path, "%") {
		return "", false, false
	}
	switch *p.PathType {
	case networkingv1.PathTypeExact:
		return p.Path, true, true
	case networkingv1.PathTypePrefix, networkingv1.PathTypeImplementationSpecific:
		if p.Path != "/" {
			return strings.TrimSuffix(p.Path, "/"), false, true
		}
		return "/", false, true
	default:
		return "", false, false
	}
}

func validPath(p string) bool {
	if !strings.HasPrefix(p, "/") || strings.Contains(p, "//") || strings.ContainsAny(p, `\?#;`) ||
		strings.IndexFunc(p, unicode.IsControl) >= 0 {
		return false
	}
	for segment := range strings.SplitSeq(p, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

func serviceAddress(services map[string]*corev1.Service, namespace string, backend *networkingv1.IngressServiceBackend) (string, error) {
	if backend == nil {
		return "", fmt.Errorf("backend must reference a Service")
	}
	svc := services[namespace+"/"+backend.Name]
	if svc == nil || svc.DeletionTimestamp != nil {
		return "", fmt.Errorf("Service %q does not exist", backend.Name)
	}
	if svc.Spec.Type == corev1.ServiceTypeExternalName {
		return "", fmt.Errorf("ExternalName Service %q is not supported", backend.Name)
	}
	ip, err := netip.ParseAddr(svc.Spec.ClusterIP)
	if err != nil || ip.Zone() != "" || !ip.Unmap().IsGlobalUnicast() {
		return "", fmt.Errorf("Service %q has no routable ClusterIP", backend.Name)
	}
	for _, port := range svc.Spec.Ports {
		matches := backend.Port.Name != "" && port.Name == backend.Port.Name ||
			backend.Port.Name == "" && backend.Port.Number > 0 && port.Port == backend.Port.Number
		if matches && (port.Protocol == "" || port.Protocol == corev1.ProtocolTCP) && port.Port > 0 && port.Port <= 65535 {
			return net.JoinHostPort(ip.String(), strconv.Itoa(int(port.Port))), nil
		}
	}
	return "", fmt.Errorf("Service %q has no matching TCP port", backend.Name)
}

func (t *Table) match(host, path string) (route, bool) {
	entries, claimed := t.byHost[host]
	if !claimed {
		if _, rest, found := strings.Cut(host, "."); found {
			entries = t.byHost["*."+rest]
		}
	}
	for _, r := range entries {
		if path == r.path || (!r.exact && (r.path == "/" || strings.HasPrefix(path, r.path+"/"))) {
			return r, true
		}
	}
	return route{}, false
}
