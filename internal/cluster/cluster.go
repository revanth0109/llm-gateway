// Package cluster keeps a live list of gateway nodes. With Redis, nodes share
// the list through heartbeats; without Redis the node sees only itself.
package cluster

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"sort"
	"time"

	"github.com/redis/go-redis/v9"
)

type Node struct {
	ID        string    `json:"id"`
	Addr      string    `json:"addr"`
	Version   string    `json:"version"`
	StartedAt time.Time `json:"started_at"`
	LastSeen  time.Time `json:"last_seen"`
}

type Registry struct {
	id    string
	addr  string
	ver   string
	ttl   time.Duration
	start time.Time

	client *redis.Client
	prefix string
	stop   chan struct{}
}

func New(client *redis.Client, prefix string, nodeID, addr, version string, ttl time.Duration) *Registry {
	if nodeID == "" {
		host, _ := os.Hostname()
		nodeID = host + "-" + randomHex(3)
	}
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	if version == "" {
		version = "dev"
	}
	return &Registry{
		id: nodeID, addr: addr, ver: version, ttl: ttl, start: time.Now(),
		client: client, prefix: prefix + "cluster:node:", stop: make(chan struct{}),
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (r *Registry) ID() string { return r.id }

func (r *Registry) self() Node {
	return Node{ID: r.id, Addr: r.addr, Version: r.ver, StartedAt: r.start, LastSeen: time.Now()}
}

// Start registers this node and sends heartbeats until Close.
func (r *Registry) Start(ctx context.Context) {
	r.register(ctx)
	if r.client == nil {
		return
	}
	go func() {
		t := time.NewTicker(r.ttl / 3)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				rctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				r.register(rctx)
				cancel()
			case <-r.stop:
				return
			}
		}
	}()
}

func (r *Registry) register(ctx context.Context) {
	if r.client == nil {
		return
	}
	b, _ := json.Marshal(r.self())
	_ = r.client.Set(ctx, r.prefix+r.id, b, r.ttl).Err()
}

// Nodes lists the live gateway nodes, sorted by id.
func (r *Registry) Nodes(ctx context.Context) []Node {
	if r.client == nil {
		return []Node{r.self()}
	}
	var nodes []Node
	iter := r.client.Scan(ctx, 0, r.prefix+"*", 100).Iterator()
	var keys []string
	for iter.Next(ctx) {
		keys = append(keys, iter.Val())
	}
	if len(keys) == 0 {
		nodes = append(nodes, r.self())
		return nodes
	}
	vals, err := r.client.MGet(ctx, keys...).Result()
	if err == nil {
		for _, v := range vals {
			s, ok := v.(string)
			if !ok {
				continue
			}
			var n Node
			if json.Unmarshal([]byte(s), &n) == nil {
				nodes = append(nodes, n)
			}
		}
	}
	if len(nodes) == 0 {
		nodes = append(nodes, r.self())
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	return nodes
}

func (r *Registry) Close() {
	select {
	case <-r.stop:
	default:
		close(r.stop)
	}
	if r.client != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = r.client.Del(ctx, r.prefix+r.id).Err()
		cancel()
	}
}
