package controller

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"frp-ingress-controller/internal/routing"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apimachinery/pkg/watch"
	corefake "k8s.io/client-go/kubernetes/typed/core/v1/fake"
	netfake "k8s.io/client-go/kubernetes/typed/networking/v1/fake"
	clienttesting "k8s.io/client-go/testing"
)

func TestControllerReconcilesCreateUpdateAndDelete(t *testing.T) {
	t.Run("allowlist", func(t *testing.T) { testControllerReconcile(t, []string{"demo", "second"}, 5, 404) })
	t.Run("all", func(t *testing.T) { testControllerReconcile(t, []string{metav1.NamespaceAll}, 3, 503) })
}

func testControllerReconcile(t *testing.T, namespaces []string, watchCount, outsideStatus int) {
	schema := runtime.NewScheme()
	if err := corev1.AddToScheme(schema); err != nil {
		t.Fatal(err)
	}
	if err := networkingv1.AddToScheme(schema); err != nil {
		t.Fatal(err)
	}
	tracker := clienttesting.NewObjectTracker(schema, serializer.NewCodecFactory(schema).UniversalDecoder())
	class := &networkingv1.IngressClass{ObjectMeta: metav1.ObjectMeta{Name: "frp"}, Spec: networkingv1.IngressClassSpec{Controller: routing.ControllerName}}
	if err := tracker.Add(class); err != nil {
		t.Fatal(err)
	}
	fake := &clienttesting.Fake{}
	fake.AddReactor("*", "*", clienttesting.ObjectReaction(tracker))
	watching := make(chan struct{})
	var watches sync.WaitGroup
	watches.Add(watchCount)
	go func() { watches.Wait(); close(watching) }()
	var watchOnce sync.Map
	fake.AddWatchReactor("*", func(a clienttesting.Action) (bool, watch.Interface, error) {
		w, err := tracker.Watch(a.GetResource(), a.GetNamespace())
		if _, loaded := watchOnce.LoadOrStore(a.GetResource().Resource+"/"+a.GetNamespace(), true); !loaded {
			watches.Done()
		}
		return true, w, err
	})
	core, networking := &corefake.FakeCoreV1{Fake: fake}, &netfake.FakeNetworkingV1{Fake: fake}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	proxy := routing.NewProxy(logger)
	c, err := New(core, networking, namespaces, "frp", "k8s.example.com", proxy, logger)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("controller did not shut down")
		}
	})
	select {
	case <-watching:
	case <-time.After(5 * time.Second):
		t.Fatalf("controller did not establish its %d watches", watchCount)
	}
	wait := func(description string, test func() bool) {
		t.Helper()
		timeout := time.NewTimer(5 * time.Second)
		defer timeout.Stop()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for !test() {
			select {
			case <-timeout.C:
				t.Fatalf("reconcile timed out: %s", description)
			case <-tick.C:
			}
		}
	}
	status := func(host, path string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = host
		w := httptest.NewRecorder()
		proxy.ServeHTTP(w, req)
		return w.Code
	}
	const host = "demo.k8s.example.com"
	makeIngress := func(namespace, name, host string) *networkingv1.Ingress {
		return &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}, Spec: networkingv1.IngressSpec{
			IngressClassName: new("frp"), Rules: []networkingv1.IngressRule{{Host: host, IngressRuleValue: networkingv1.IngressRuleValue{
				HTTP: &networkingv1.HTTPIngressRuleValue{Paths: []networkingv1.HTTPIngressPath{{Path: "/v1", PathType: new(networkingv1.PathTypePrefix),
					Backend: networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{Name: "example", Port: networkingv1.ServiceBackendPort{Number: 80}}},
				}}},
			}}},
		}}
	}
	wait("initial sync", c.Ready)
	if _, err := networking.Ingresses("outside").Create(ctx, makeIngress("outside", "hidden", "hidden.k8s.example.com"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	ing, err := networking.Ingresses("demo").Create(ctx, makeIngress("demo", "demo", host), metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	wait("create /v1", func() bool { return status(host, "/v1") == 503 })
	wait("route visibility in a new namespace", func() bool { return status("hidden.k8s.example.com", "/v1") == outsideStatus })
	ing.Spec.Rules[0].HTTP.Paths[0].Path = "/v2"
	if _, err := networking.Ingresses("demo").Update(ctx, ing, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	wait("replace /v1 with /v2", func() bool { return status(host, "/v1") == 404 && status(host, "/v2") == 503 })
	if err := networking.IngressClasses().Delete(ctx, "frp", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	wait("delete class and disable routes", func() bool { return !c.Ready() && status(host, "/v2") == 404 })
	if _, err := networking.IngressClasses().Create(ctx, class, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	wait("restore class and routes", func() bool { return c.Ready() && status(host, "/v2") == 503 })
	if err := networking.Ingresses("demo").Delete(ctx, "demo", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	wait("delete /v2", func() bool { return status(host, "/v2") == 404 })
	for _, action := range fake.Actions() {
		if action.GetVerb() != "list" && action.GetVerb() != "watch" {
			continue
		}
		if action.GetResource().Resource == "ingressclasses" {
			switch a := action.(type) {
			case clienttesting.ListAction:
				if a.GetListRestrictions().Fields.String() != "metadata.name=frp" {
					t.Errorf("unscoped class list: %+v", a)
				}
			case clienttesting.WatchAction:
				if a.GetWatchRestrictions().Fields.String() != "metadata.name=frp" {
					t.Errorf("unscoped class watch: %+v", a)
				}
			}
		} else if !slices.Contains(namespaces, action.GetNamespace()) {
			t.Errorf("unexpected namespace in action %+v", action)
		}
	}
}
