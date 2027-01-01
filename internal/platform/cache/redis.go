package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

type RedisConfig struct {
	Host     string
	Port     string
	Password string
	DB       int
	PoolSize int
}

type RedisCache struct {
	client *redis.Client
}

func (r *RedisCache) RateLimit(ctx context.Context, key string, maxAttempts int, window, blockFor time.Duration) (bool, time.Duration, error) {
	const script = `
local blocked_until = redis.call('HGET', KEYS[1], 'blocked_until')
local now = tonumber(ARGV[1])
if blocked_until and tonumber(blocked_until) > now then
  return {1, math.ceil((tonumber(blocked_until) - now) / 1000)}
end
local count = redis.call('HINCRBY', KEYS[1], 'count', 1)
if count == 1 then redis.call('PEXPIRE', KEYS[1], ARGV[2]) end
if count > tonumber(ARGV[3]) then
  local until = now + tonumber(ARGV[4])
  redis.call('HSET', KEYS[1], 'blocked_until', until)
  redis.call('PEXPIRE', KEYS[1], ARGV[4])
  return {1, math.ceil(tonumber(ARGV[4]) / 1000)}
end
return {0, 0}`
	result, err := r.client.Eval(ctx, script, []string{key}, time.Now().UnixMilli(), window.Milliseconds(), maxAttempts, blockFor.Milliseconds()).Int64Slice()
	if err != nil {
		return false, 0, err
	}
	if len(result) != 2 || result[0] == 0 {
		return false, 0, nil
	}
	return true, time.Duration(result[1]) * time.Second, nil
}

func NewRedis(cfg RedisConfig) (*RedisCache, error) {
	client := redis.NewClient(&redis.Options{
		Addr:         fmt.Sprintf("%s:%s", cfg.Host, cfg.Port),
		Password:     cfg.Password,
		DB:           cfg.DB,
		PoolSize:     cfg.PoolSize,
		MinIdleConns: 3,
		DialTimeout:  5 * time.Second,
		ReadTimeout:  3 * time.Second,
		WriteTimeout: 3 * time.Second,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := client.Ping(ctx).Result(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("ping redis: %w", err)
	}
	return &RedisCache{client: client}, nil
}

func (r *RedisCache) Get(ctx context.Context, key string, dest any) error {
	data, err := r.client.Get(ctx, key).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return ErrMiss
		}
		return err
	}
	return json.Unmarshal([]byte(data), dest)
}

func (r *RedisCache) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return r.client.Set(ctx, key, data, ttl).Err()
}

func (r *RedisCache) DeleteByPattern(ctx context.Context, pattern string) error {
	iter := r.client.Scan(ctx, 0, pattern, 100).Iterator()
	var keys []string
	for iter.Next(ctx) {
		keys = append(keys, iter.Val())
	}
	if err := iter.Err(); err != nil {
		return err
	}
	if len(keys) == 0 {
		return nil
	}
	return r.client.Del(ctx, keys...).Err()
}

func (r *RedisCache) Ping(ctx context.Context) error {
	return r.client.Ping(ctx).Err()
}

func (r *RedisCache) Close() error {
	return r.client.Close()
}
