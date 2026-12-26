package keystore

import (
	"context"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func legacyRedis(t *testing.T) (*miniredis.Miniredis, *redis.Client, *Redis) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { client.Close() })
	return mr, client, NewRedis(client, "gw:")
}

func seedLegacyKey(t *testing.T, client *redis.Client, name, value, raw string) {
	t.Helper()
	ctx := context.Background()
	if err := client.HSet(ctx, "gw:keystore:keys", name, raw).Err(); err != nil {
		t.Fatal(err)
	}
	if err := client.HSet(ctx, "gw:keystore:values", value, name).Err(); err != nil {
		t.Fatal(err)
	}
}

func TestRedisMigrateLegacyKeys(t *testing.T) {
	_, client, store := legacyRedis(t)
	seedLegacyKey(t, client, "old", "sk-gw-old", `{"name":"old","value":"sk-gw-old","team":"eng","budget_usd":5,"allowed_routes":["*"]}`)
	seedLegacyKey(t, client, "custom", "my-custom-secret", `{"name":"custom","value":"my-custom-secret","disabled":true}`)
	// An old plain text entry that no longer has a key entry.
	if err := client.HSet(context.Background(), "gw:keystore:values", "sk-gw-orphan", "gone").Err(); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	k, ok, err := store.GetKey(ctx, "sk-gw-old")
	if err != nil || !ok {
		t.Fatalf("get old key: ok=%v err=%v", ok, err)
	}
	if k.Name != "old" || k.Team != "eng" || k.BudgetUSD != 5 || k.ValueHash != HashValue("sk-gw-old") {
		t.Fatalf("migrated key = %+v", k)
	}
	k2, ok, err := store.GetKey(ctx, "my-custom-secret")
	if err != nil || !ok || k2.Name != "custom" || !k2.Disabled {
		t.Fatalf("get custom key: ok=%v err=%v key=%+v", ok, err, k2)
	}

	// The plain text values index entries are gone, and hash entries exist.
	for _, old := range []string{"sk-gw-old", "my-custom-secret", "sk-gw-orphan"} {
		if err := client.HGet(ctx, "gw:keystore:values", old).Err(); err != redis.Nil {
			t.Fatalf("plain text values entry %q still exists: %v", old, err)
		}
	}
	for name, value := range map[string]string{"old": "sk-gw-old", "custom": "my-custom-secret"} {
		got, err := client.HGet(ctx, "gw:keystore:values", HashValue(value)).Result()
		if err != nil || got != name {
			t.Fatalf("hash index for %q = %q, err=%v", name, got, err)
		}
		raw, err := client.HGet(ctx, "gw:keystore:keys", name).Result()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(raw, value) {
			t.Fatalf("key %q still contains plain text value: %s", name, raw)
		}
		if !strings.Contains(raw, "value_hash") {
			t.Fatalf("key %q has no value_hash: %s", name, raw)
		}
	}

	// A second run changes nothing and returns no error.
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if _, ok, err := store.GetKey(ctx, "sk-gw-old"); err != nil || !ok {
		t.Fatalf("get after second migrate: ok=%v err=%v", ok, err)
	}
}

func TestRedisLegacyKeyWorksBeforeMigrate(t *testing.T) {
	_, client, store := legacyRedis(t)
	seedLegacyKey(t, client, "old", "sk-gw-old", `{"name":"old","value":"sk-gw-old"}`)

	ctx := context.Background()
	k, ok, err := store.GetKey(ctx, "sk-gw-old")
	if err != nil || !ok || k.Name != "old" {
		t.Fatalf("get legacy key: ok=%v err=%v key=%+v", ok, err, k)
	}
	if err := client.HGet(ctx, "gw:keystore:values", "sk-gw-old").Err(); err != redis.Nil {
		t.Fatalf("plain text values entry still exists: %v", err)
	}
	if got, err := client.HGet(ctx, "gw:keystore:values", HashValue("sk-gw-old")).Result(); err != nil || got != "old" {
		t.Fatalf("hash index = %q, err=%v", got, err)
	}
	raw, err := client.HGet(ctx, "gw:keystore:keys", "old").Result()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "sk-gw-old") {
		t.Fatalf("key still contains plain text value: %s", raw)
	}
}
