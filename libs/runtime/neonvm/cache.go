package neonvm

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/tools/cache"
)

// DefaultCacheSyncTimeout bounds Start's wait for the first list.
const DefaultCacheSyncTimeout = 30 * time.Second

// pendingTTL is how long a write waits for the informer to deliver it
// before reads of that VM trust the cache again. Watch events arrive in
// order, so only a relist that skips the written version leaves a write
// pending this long.
const pendingTTL = time.Minute

// vmCache is the informer over the instance's VirtualMachines. Reads come
// from it; the Runtime's own writes are read back from the API server until
// the informer has delivered them (read-your-writes), and so is a VM the
// cache does not have, which another replica may have just created.
type vmCache struct {
	informer cache.SharedIndexInformer
	ns       string
	cancel   context.CancelFunc
	done     chan struct{}

	mu sync.Mutex
	// pending holds, by VM name, writes the informer has not delivered
	// yet.
	pending map[string]pendingWrite
}

// pendingWrite is a write of a VM: an object version, or a delete.
type pendingWrite struct {
	resourceVersion string
	deleting        bool
	at              time.Time
}

// Start runs an informer over the instance's VirtualMachines (namespace
// Config.Namespace, label pigeon.instance=Config.Instance) and waits up to
// Config.CacheSyncTimeout for its first list. Afterwards
// InspectCompute, ListComputes and the reads inside StartCompute,
// StopCompute and ResizeCompute use the cache; writes still go to the API
// server. Without Start every read goes to the API server. Stop ends the
// informer.
func (r *Runtime) Start(ctx context.Context) error {
	if r.cache.Load() != nil {
		return errors.New("neonvm: cache already started")
	}
	inf := dynamicinformer.NewFilteredDynamicInformer(r.dyn, GVR, r.cfg.Namespace, 0, cache.Indexers{},
		func(o *metav1.ListOptions) { o.LabelSelector = r.selector() }).Informer()
	c := &vmCache{informer: inf, ns: r.cfg.Namespace, done: make(chan struct{}), pending: map[string]pendingWrite{}}
	if _, err := inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    c.observed,
		UpdateFunc: func(_, obj any) { c.observed(obj) },
		DeleteFunc: c.observedDelete,
	}); err != nil {
		return fmt.Errorf("neonvm: cache: %w", err)
	}
	if err := inf.SetWatchErrorHandlerWithContext(func(ctx context.Context, _ *cache.Reflector, err error) {
		r.log.WarnContext(ctx, "neonvm: virtual machine watch failed; relisting", "namespace", r.cfg.Namespace, "err", err)
	}); err != nil {
		return fmt.Errorf("neonvm: cache: %w", err)
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	c.cancel = cancel
	go func() {
		defer close(c.done)
		inf.RunWithContext(runCtx)
	}()
	syncCtx, stop := context.WithTimeout(ctx, r.cfg.CacheSyncTimeout)
	defer stop()
	start := time.Now()
	if !cache.WaitForCacheSync(syncCtx.Done(), inf.HasSynced) {
		c.stop()
		return fmt.Errorf("neonvm: virtual machine cache did not sync within %v: %w", r.cfg.CacheSyncTimeout, context.Cause(syncCtx))
	}
	r.cache.Store(c)
	r.log.InfoContext(ctx, "neonvm: virtual machine cache synced", "namespace", r.cfg.Namespace,
		"instance", r.cfg.Instance, "vms", len(inf.GetStore().ListKeys()), "took", time.Since(start).Round(time.Millisecond))
	return nil
}

// Stop ends the informer started by Start; reads go to the API server
// again.
func (r *Runtime) Stop() {
	if c := r.cache.Swap(nil); c != nil {
		c.stop()
	}
}

func (c *vmCache) stop() {
	c.cancel()
	<-c.done
}

func (r *Runtime) selector() string { return LabelInstance + "=" + r.cfg.Instance }

// cached returns the cached VM name, or false if the cache does not have
// it or a write of it is pending. The object is shared: callers must not
// change it.
func (c *vmCache) cached(name string) (*unstructured.Unstructured, bool) {
	if c.isPending(name) {
		return nil, false
	}
	obj, ok, err := c.informer.GetIndexer().GetByKey(c.ns + "/" + name)
	if err != nil || !ok {
		return nil, false
	}
	u, ok := obj.(*unstructured.Unstructured)
	return u, ok
}

func (c *vmCache) isPending(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.pending[name]
	if ok && time.Since(p.at) > pendingTTL {
		delete(c.pending, name)
		return false
	}
	return ok
}

// pendingNames returns the VMs whose writes the informer has not delivered.
func (c *vmCache) pendingNames() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.pending))
	for name, p := range c.pending {
		if time.Since(p.at) > pendingTTL {
			delete(c.pending, name)
			continue
		}
		out = append(out, name)
	}
	return out
}

// wrote records a write; reads of name go to the API server until the
// informer delivers it.
func (c *vmCache) wrote(name string, w pendingWrite) {
	w.at = time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	// The informer may have delivered the write before we got here.
	obj, ok, err := c.informer.GetIndexer().GetByKey(c.ns + "/" + name)
	if err == nil {
		u, _ := obj.(*unstructured.Unstructured)
		switch {
		case w.deleting && (!ok || (u != nil && u.GetDeletionTimestamp() != nil)):
			return
		case !w.deleting && ok && u != nil &&
			(u.GetResourceVersion() == w.resourceVersion || newerVersion(u.GetResourceVersion(), w.resourceVersion)):
			return
		}
	}
	c.pending[name] = w
}

func (c *vmCache) observed(obj any) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.pending[u.GetName()]
	if !ok {
		return
	}
	rv := u.GetResourceVersion()
	if (p.deleting && u.GetDeletionTimestamp() != nil) ||
		(!p.deleting && (rv == p.resourceVersion || newerVersion(rv, p.resourceVersion))) {
		delete(c.pending, u.GetName())
	}
}

func (c *vmCache) observedDelete(obj any) {
	key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(obj)
	if err != nil {
		return
	}
	_, name, err := cache.SplitMetaNamespaceKey(key)
	if err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.pending, name)
}

// newerVersion reports whether resource version a is newer than b.
// Resource versions are opaque, but the API server's are etcd revisions;
// when either does not parse, it reports false and the write stays
// pending until the exact version arrives or pendingTTL passes.
func newerVersion(a, b string) bool {
	x, err1 := strconv.ParseUint(a, 10, 64)
	y, err2 := strconv.ParseUint(b, 10, 64)
	return err1 == nil && err2 == nil && x > y
}

// get reads VM name: from the cache when it has a current copy, otherwise
// from the API server. The result is shared: callers must not change it.
func (r *Runtime) get(ctx context.Context, name string) (*unstructured.Unstructured, error) {
	if c := r.cache.Load(); c != nil {
		if u, ok := c.cached(name); ok {
			r.metrics.read(ctx, sourceCache)
			return u, nil
		}
	}
	return r.getLive(ctx, name)
}

// list returns the instance's VMs.
func (r *Runtime) list(ctx context.Context) ([]*unstructured.Unstructured, error) {
	c := r.cache.Load()
	if c == nil {
		r.metrics.read(ctx, sourceAPI)
		var out []*unstructured.Unstructured
		opts := metav1.ListOptions{LabelSelector: r.selector()}
		for {
			list, err := r.client.List(ctx, opts)
			if err != nil {
				return nil, err
			}
			for i := range list.Items {
				out = append(out, &list.Items[i])
			}
			if opts.Continue = list.GetContinue(); opts.Continue == "" {
				return out, nil
			}
		}
	}
	r.metrics.read(ctx, sourceCache)
	byName := map[string]*unstructured.Unstructured{}
	for _, obj := range c.informer.GetIndexer().List() {
		if u, ok := obj.(*unstructured.Unstructured); ok && r.owns(u) {
			byName[u.GetName()] = u
		}
	}
	// Our own writes the informer has not delivered are read back.
	for _, name := range c.pendingNames() {
		r.metrics.read(ctx, sourceAPI)
		u, err := r.client.Get(ctx, name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			delete(byName, name)
		case err != nil:
			return nil, err
		case r.owns(u):
			byName[name] = u
		}
	}
	out := make([]*unstructured.Unstructured, 0, len(byName))
	for _, u := range byName {
		out = append(out, u)
	}
	return out, nil
}

// wrote records a write of name for read-your-writes.
func (r *Runtime) wrote(name string, w pendingWrite) {
	if c := r.cache.Load(); c != nil {
		c.wrote(name, w)
	}
}
