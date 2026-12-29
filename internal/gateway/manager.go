package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	apps "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	u "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

var (
	gateways     = schema.GroupVersionResource{Group: "networking.frp.io", Version: "v1alpha1", Resource: "frpgateways"}
	deployments  = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	configs      = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	certificates = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}
)

const ownerLabel = "networking.frp.io/gateway-uid"

type manager struct {
	client            dynamic.Interface
	ns, scope, runner string
	base              apps.Deployment
	log               *slog.Logger
}

func Run(ctx context.Context, log *slog.Logger) error {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return err
	}
	cfg.Timeout = 15 * time.Second
	client, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return err
	}
	m := manager{client: client, ns: os.Getenv("NAMESPACE"), scope: os.Getenv("SCOPE"), runner: os.Getenv("RUNNER"), log: log}
	if err = json.Unmarshal([]byte(os.Getenv("WORKER")), &m.base); err != nil {
		return err
	}
	if m.ns == "" || m.scope == "" || m.runner == "" || m.base.Namespace != m.ns || len(m.base.Spec.Template.Spec.Containers) != 2 {
		return fmt.Errorf("invalid manager environment")
	}
	var synced atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !synced.Load() {
			w.WriteHeader(503)
		}
	})
	srv := http.Server{Addr: ":8081", Handler: mux, ReadHeaderTimeout: 3 * time.Second}
	defer srv.Close()
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe() }()
	for {
		err = m.sync(ctx)
		synced.Store(err == nil)
		if err != nil {
			log.Error("list gateways", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
		}
	}
}
func (m *manager) resource(r schema.GroupVersionResource) dynamic.ResourceInterface {
	return m.client.Resource(r).Namespace(m.ns)
}
func (m *manager) sync(ctx context.Context) error {
	list, err := m.resource(gateways).List(ctx, meta.ListOptions{})
	if err != nil {
		return err
	}
	sort.Slice(list.Items, func(i, j int) bool {
		a, b := &list.Items[i], &list.Items[j]
		x, y := a.GetCreationTimestamp(), b.GetCreationTimestamp()
		if x.Equal(&y) {
			return a.GetName() < b.GetName()
		}
		return x.Before(&y)
	})
	var claims []string
	for i := range list.Items {
		g := &list.Items[i]
		if g.GetDeletionTimestamp() != nil {
			continue
		}
		var s Spec
		raw, err := json.Marshal(g.Object["spec"])
		if err == nil {
			err = json.Unmarshal(raw, &s)
		}
		if err == nil {
			err = s.validate(m.scope)
		}
		if err == nil {
			for _, d := range s.Domains {
				if overlaps(d, claims) {
					err = fmt.Errorf("domain already claimed: %s", d)
					break
				}
			}
		}
		ready := false
		if err == nil {
			claims = append(claims, s.Domains...)
			ready, err = m.reconcile(ctx, g, s)
		} // Invalid changes must never tear down the last working deployment.
		msg := "Waiting for workers and FRP registration"
		if err != nil {
			ready = false
			msg = err.Error()
		} else if ready {
			msg = "Registered"
		}
		status := map[string]any{"ready": ready, "message": msg, "domains": strings.Join(s.Domains, ","), "observedGeneration": g.GetGeneration()}
		if !reflect.DeepEqual(status, g.Object["status"]) {
			g.Object["status"] = status
			if _, err = m.resource(gateways).UpdateStatus(ctx, g, meta.UpdateOptions{}); err != nil {
				m.log.Error("update status", "gateway", g.GetName(), "error", err)
			}
		}
	}
	return nil
}

type desired map[schema.GroupVersionResource]map[string]bool

func (m *manager) reconcile(ctx context.Context, g *u.Unstructured, s Spec) (bool, error) {
	keep := desired{configs: {}, deployments: {}, certificates: {}}
	ready := true
	for _, domain := range s.Domains {
		name := fmt.Sprintf("frpgw-%.20x", sha256.Sum256([]byte(string(g.GetUID())+":"+domain)))
		cert := s.Certificate.SecretName
		if cert == "" {
			cert = name + "-tls"
			keep[certificates][name] = true
			spec := map[string]any{"secretName": cert, "dnsNames": []any{"*." + domain}, "issuerRef": map[string]any{"kind": "ClusterIssuer", "name": s.Certificate.ClusterIssuer, "group": "cert-manager.io"}}
			if _, err := m.ensure(ctx, g, certificates, name, map[string]any{"kind": "Certificate", "spec": spec}); err != nil {
				return false, err
			}
		}
		cfg := s.config(name, domain)
		keep[configs][name] = true
		if _, err := m.ensure(ctx, g, configs, name, map[string]any{"kind": "ConfigMap", "data": map[string]any{"frpc.toml": cfg}}); err != nil {
			return false, err
		}
		d := m.worker(s, name, domain, cert, cfg)
		obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(d)
		if err != nil {
			return false, err
		}
		delete(obj, "status")
		keep[deployments][name] = true
		live, err := m.ensure(ctx, g, deployments, name, obj)
		if err != nil {
			return false, err
		}
		count := func(k string) int64 { v, _, _ := u.NestedInt64(live.Object, "status", k); return v }
		ready = ready && live.GetGeneration() > 0 && count("observedGeneration") == live.GetGeneration() && count("updatedReplicas") == 1 && count("readyReplicas") == 1 && count("replicas") == 1
	}
	return ready, m.prune(ctx, g, keep)
}
func (m *manager) ensure(ctx context.Context, g *u.Unstructured, r schema.GroupVersionResource, name string, obj map[string]any) (*u.Unstructured, error) {
	api := m.resource(r)
	want := &u.Unstructured{Object: obj}
	want.SetName(name)
	want.SetNamespace(m.ns)
	want.SetAPIVersion(r.GroupVersion().String())
	labels := want.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	labels[ownerLabel] = string(g.GetUID())
	want.SetLabels(labels)
	controller := true
	want.SetOwnerReferences([]meta.OwnerReference{{APIVersion: g.GetAPIVersion(), Kind: g.GetKind(), Name: g.GetName(), UID: g.GetUID(), Controller: &controller}})
	raw, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	const hash = "networking.frp.io/desired"
	sum := fmt.Sprintf("%x", sha256.Sum256(raw))
	want.SetAnnotations(map[string]string{hash: sum})
	old, err := api.Get(ctx, name, meta.GetOptions{})
	if apierrors.IsNotFound(err) {
		return api.Create(ctx, want, meta.CreateOptions{})
	}
	if err != nil {
		return nil, err
	}
	if !meta.IsControlledBy(old, g) || old.GetDeletionTimestamp() != nil {
		return nil, fmt.Errorf("%s/%s occupied or terminating", r.Resource, name)
	}
	if old.GetAnnotations()[hash] == sum && old.GetLabels()[ownerLabel] == string(g.GetUID()) && (r != configs || reflect.DeepEqual(old.Object["data"], obj["data"])) {
		return old, nil
	}
	want.SetResourceVersion(old.GetResourceVersion())
	want.SetUID(old.GetUID())
	want.SetFinalizers(old.GetFinalizers())
	return api.Update(ctx, want, meta.UpdateOptions{})
}
func (m *manager) prune(ctx context.Context, g *u.Unstructured, keep desired) error {
	for _, r := range []schema.GroupVersionResource{deployments, configs, certificates} {
		api := m.resource(r)
		list, err := api.List(ctx, meta.ListOptions{LabelSelector: ownerLabel + "=" + string(g.GetUID())})
		if r == certificates && apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		for i := range list.Items {
			o := &list.Items[i]
			if keep[r][o.GetName()] || !meta.IsControlledBy(o, g) {
				continue
			}
			uid := o.GetUID()
			if err := api.Delete(ctx, o.GetName(), meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
				return err
			}
		}
	}
	return nil
}
