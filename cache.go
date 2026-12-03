package bridge

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"strings"

	"github.com/redis/go-redis/v9"
)

// PHPCache invalidates entries in Laravel PHP's redis cache store, so PHP
// pages do not serve stale data after the Go side has written. It only
// deletes; it never writes PHP cache values.
//
// Keys follow Laravel's RedisStore: redis prefix + cache prefix + key.
// Tagged entries follow RedisTaggedCache: the item key is
// sha1("tag:a:entries|tag:b:entries") + ":" + key, and each tag keeps a
// sorted set "tag:<name>:entries" listing its item keys.
type PHPCache struct {
	// Client must point at the redis connection and database the PHP cache
	// store uses (config('cache.stores.redis.connection') → often the
	// "cache" connection, database 1).
	Client *redis.Client
	// Prefix = config('database.redis.options.prefix') +
	// config('cache.prefix'), exactly as PHP concatenates them.
	Prefix string
}

// Forget deletes an untagged cache key (Cache::forget($key)).
func (c PHPCache) Forget(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	full := make([]string, len(keys))
	for i, k := range keys {
		full[i] = c.Prefix + k
	}
	return c.Client.Del(ctx, full...).Err()
}

// TaggedKey returns the stored key of Cache::tags($tags)->...($key),
// without the redis/cache prefix.
func TaggedKey(tags []string, key string) string {
	ids := make([]string, len(tags))
	for i, t := range tags {
		ids[i] = "tag:" + t + ":entries"
	}
	sum := sha1.Sum([]byte(strings.Join(ids, "|")))
	return hex.EncodeToString(sum[:]) + ":" + key
}

// ForgetTagged deletes one tagged entry (Cache::tags($tags)->forget($key)).
func (c PHPCache) ForgetTagged(ctx context.Context, tags []string, key string) error {
	return c.Forget(ctx, TaggedKey(tags, key))
}

// FlushTags deletes every entry stored under any of the tags and the tag
// sets themselves (Cache::tags($tags)->flush()).
func (c PHPCache) FlushTags(ctx context.Context, tags ...string) error {
	for _, t := range tags {
		set := c.Prefix + "tag:" + t + ":entries"
		var cursor uint64
		for {
			members, next, err := c.Client.ZScan(ctx, set, cursor, "*", 1000).Result()
			if err != nil {
				return err
			}
			// ZSCAN returns member, score pairs.
			var keys []string
			for i := 0; i < len(members); i += 2 {
				keys = append(keys, c.Prefix+members[i])
			}
			if len(keys) > 0 {
				if err := c.Client.Del(ctx, keys...).Err(); err != nil {
					return err
				}
			}
			if cursor = next; cursor == 0 {
				break
			}
		}
		if err := c.Client.Del(ctx, set).Err(); err != nil {
			return err
		}
	}
	return nil
}
