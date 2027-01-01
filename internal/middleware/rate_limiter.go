package middleware

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ganiramadhan/starter-go/internal/platform/cache"
	"github.com/gofiber/fiber/v2"
)

var sharedRateLimitCache cache.Cache

func SetRateLimitCache(c cache.Cache) { sharedRateLimitCache = c }

type loginRateBucket struct {
	count    int
	resetAt  time.Time
	blocked  bool
	blockTil time.Time
}

var (
	loginRateMu      sync.Mutex
	loginRateBuckets = map[string]loginRateBucket{}
	loginRatePruned  time.Time
)

func SensitiveRateLimiter(maxAttempts int, window, blockFor time.Duration, message string) fiber.Handler {
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	if window <= 0 {
		window = time.Minute
	}
	if blockFor <= 0 {
		blockFor = window
	}
	if strings.TrimSpace(message) == "" {
		message = "Too many requests. Please try again later."
	}

	return func(c *fiber.Ctx) error {
		key := rateLimitKey(c)
		if sharedRateLimitCache != nil {
			blocked, retryAfter, err := sharedRateLimitCache.RateLimit(c.Context(), "saku:ratelimit:"+key, maxAttempts, window, blockFor)
			if err == nil {
				if blocked {
					c.Set("Retry-After", fmt.Sprintf("%.0f", retryAfter.Seconds()))
					return fiber.NewError(http.StatusTooManyRequests, message)
				}
				return c.Next()
			}
		}
		now := time.Now()

		loginRateMu.Lock()
		pruneRateBuckets(now)
		bucket := loginRateBuckets[key]
		if bucket.resetAt.IsZero() || now.After(bucket.resetAt) {
			bucket = loginRateBucket{resetAt: now.Add(window)}
		}
		if bucket.blocked && now.Before(bucket.blockTil) {
			c.Set("Retry-After", fmt.Sprintf("%.0f", time.Until(bucket.blockTil).Seconds()))
			loginRateMu.Unlock()
			return fiber.NewError(http.StatusTooManyRequests, message)
		}
		bucket.count++
		if bucket.count > maxAttempts {
			bucket.blocked = true
			bucket.blockTil = now.Add(blockFor)
			bucket.resetAt = bucket.blockTil
			loginRateBuckets[key] = bucket
			c.Set("Retry-After", fmt.Sprintf("%.0f", blockFor.Seconds()))
			loginRateMu.Unlock()
			return fiber.NewError(http.StatusTooManyRequests, message)
		}
		loginRateBuckets[key] = bucket
		loginRateMu.Unlock()

		return c.Next()
	}
}

// c.Body() is cached by Fiber, so inspecting it here does not consume it.
func rateLimitKey(c *fiber.Ctx) string {
	identifier := ""
	var body map[string]json.RawMessage
	if len(c.Body()) > 0 && json.Unmarshal(c.Body(), &body) == nil {
		for _, field := range []string{"email", "identifier", "username", "phone"} {
			var value string
			if raw, ok := body[field]; ok && json.Unmarshal(raw, &value) == nil {
				identifier = strings.ToLower(strings.TrimSpace(value))
				if identifier != "" {
					break
				}
			}
		}
	}
	return strings.Join([]string{c.IP(), c.Method(), c.Path(), identifier}, ":")
}

func pruneRateBuckets(now time.Time) {
	if !loginRatePruned.IsZero() && now.Sub(loginRatePruned) < time.Minute {
		return
	}
	for key, bucket := range loginRateBuckets {
		if bucket.resetAt.IsZero() || now.After(bucket.resetAt.Add(time.Minute)) {
			delete(loginRateBuckets, key)
		}
	}
	loginRatePruned = now
}

func LoginRateLimiter() fiber.Handler {
	return SensitiveRateLimiter(
		5,
		time.Minute,
		5*time.Minute,
		"Too many login attempts. Please try again later.",
	)
}
