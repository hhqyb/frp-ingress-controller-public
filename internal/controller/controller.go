package controller

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"

	"frp-ingress-controller/internal/routing"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	netclient "k8s.io/client-go/kubernetes/typed/networking/v1"
	"k8s.io/client-go/tools/cache"
)

type Controller struct {
	classes    cache.SharedIndexInformer
	ingresses  []cache.SharedIndexInformer
	services   []cache.SharedIndexInformer
	className  string
	suffix     string
	proxy      *routing.Proxy
	logger     *slog.Logger
	enqueue    chan struct{}
	ready      atomic.Bool
	lastIssues []string
	lastCount  int
}

func New(core coreclient.CoreV1Interface, networking netclient.NetworkingV1Interface, namespaces []string, className, suffix string, proxy *routing.Proxy, logger *slog.Logger) (*Controller, error) {
	classes := networking.IngressClasses()
	c := &Controller{
		classes:   informer(&networkingv1.IngressClass{}, classes.List, classes.Watch, fields.OneTermEqualSelector("metadata.name", className).String()),
		className: className, suffix: suffix, proxy: proxy, logger: logger, enqueue: make(chan struct{}, 1), lastCount: -1,
	}
	for _, ns := range namespaces {
		ingress, service := networking.Ingresses(ns), core.Services(ns)
		c.ingresses = append(c.ingresses, informer(&networkingv1.Ingress{}, ingress.List, ingress.Watch, ""))
		c.services = append(c.services, informer(&corev1.Service{}, service.List, service.Watch, ""))
	}
	changed := func() {
		select {
		case c.enqueue <- struct{}{}:
		default:
		}
	}
	for _, inf := range c.informers() {
		_, err := inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc: func(_ any) { changed() }, UpdateFunc: func(_, _ any) { changed() }, DeleteFunc: func(_ any) { changed() },
		})
		if err != nil {
			return nil, err
		}
	}
	return c, nil
}

type standardListWatch struct{ *cache.ListWatch }

// Older API servers can ignore the streaming-list parameters without sending
// an initial-events bookmark. Use ordinary LIST + WATCH on every version.
func (standardListWatch) IsWatchListSemanticsUnSupported() bool { return true }

func informer[L runtime.Object](item runtime.Object, list func(context.Context, metav1.ListOptions) (L, error), observe func(context.Context, metav1.ListOptions) (watch.Interface, error), selector string) cache.SharedIndexInformer {
	return cache.NewSharedIndexInformer(standardListWatch{&cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, opts metav1.ListOptions) (runtime.Object, error) {
			opts.FieldSelector = selector
			return list(ctx, opts)
		},
		WatchFuncWithContext: func(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error) {
			opts.FieldSelector = selector
			return observe(ctx, opts)
		},
	}}, item, 0, nil)
}

func (c *Controller) informers() []cache.SharedIndexInformer {
	all := []cache.SharedIndexInformer{c.classes}
	all = append(all, c.ingresses...)
	return append(all, c.services...)
}

func (c *Controller) Ready() bool { return c.ready.Load() }

func (c *Controller) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	defer c.ready.Store(false)
	var synced []cache.InformerSynced
	for _, inf := range c.informers() {
		synced = append(synced, inf.HasSynced)
		wg.Go(func() { inf.RunWithContext(ctx) })
	}
	if !cache.WaitForCacheSync(ctx.Done(), synced...) {
		return
	}
	c.reconcile()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.enqueue:
			c.reconcile()
		}
	}
}

func (c *Controller) reconcile() {
	var class *networkingv1.IngressClass
	if obj, exists, err := c.classes.GetStore().GetByKey(c.className); err == nil && exists {
		class = obj.(*networkingv1.IngressClass)
	}
	var ingresses []*networkingv1.Ingress
	for _, inf := range c.ingresses {
		for _, obj := range inf.GetStore().List() {
			ingresses = append(ingresses, obj.(*networkingv1.Ingress))
		}
	}
	var services []*corev1.Service
	for _, inf := range c.services {
		for _, obj := range inf.GetStore().List() {
			services = append(services, obj.(*corev1.Service))
		}
	}
	table, issues := routing.Compile(ingresses, services, class, c.className, c.suffix)
	owned := routing.OwnsClass(class, c.className)
	if !owned {
		issues = append(issues, "IngressClass missing, terminating, or not owned by this controller")
	}
	c.proxy.Update(table)
	if !slices.Equal(issues, c.lastIssues) {
		for _, issue := range issues {
			c.logger.Warn("route configuration", "issue", issue)
		}
		c.lastIssues = issues
	}
	if c.lastCount != table.Count() || c.ready.Load() != owned {
		c.logger.Info("routing snapshot updated", "entries", table.Count(), "class_ready", owned)
		c.lastCount = table.Count()
	}
	c.ready.Store(owned)
}
