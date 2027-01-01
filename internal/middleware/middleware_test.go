package middleware

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ganiramadhan/starter-go/internal/domain"
	"github.com/ganiramadhan/starter-go/internal/dto"
	"github.com/ganiramadhan/starter-go/pkg/httpx"
	"github.com/ganiramadhan/starter-go/pkg/jwt"
	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"
)

func newAppWithErrorHandler() *fiber.App {
	return fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
}

func decode(t *testing.T, body io.Reader) dto.APIResponse {
	t.Helper()
	var resp dto.APIResponse
	if err := json.NewDecoder(body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return resp
}

func TestAuthRequired(t *testing.T) {
	mgr := jwt.New("test-secret", time.Hour)
	uid := uuid.New()
	validToken, _ := mgr.Generate(uid, "john@example.com", "user")

	app := newAppWithErrorHandler()
	app.Use(AuthRequired(mgr))
	app.Get("/me", func(c *fiber.Ctx) error {
		got, _ := c.Locals(httpx.LocalUserID).(uuid.UUID)
		if got != uid {
			t.Errorf("UserID local = %s, want %s", got, uid)
		}
		return c.SendStatus(http.StatusOK)
	})

	cases := []struct {
		name   string
		header string
		status int
	}{
		{"no header", "", http.StatusUnauthorized},
		{"missing prefix", validToken, http.StatusUnauthorized},
		{"empty token", "Bearer ", http.StatusUnauthorized},
		{"invalid token", "Bearer not-a-jwt", http.StatusUnauthorized},
		{"valid", "Bearer " + validToken, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/me", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != tc.status {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.status)
			}
		})
	}
}

func TestRequireAdmin(t *testing.T) {
	app := newAppWithErrorHandler()
	app.Get("/admin", func(c *fiber.Ctx) error {
		c.Locals(httpx.LocalRole, c.Query("role"))
		return RequireAdmin(c)
	}, func(c *fiber.Ctx) error { return c.SendStatus(http.StatusOK) })

	t.Run("non-admin", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/admin?role=user", nil)
		resp, _ := app.Test(req)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("status = %d", resp.StatusCode)
		}
	})
	t.Run("admin", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/admin?role=admin", nil)
		resp, _ := app.Test(req)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("status = %d", resp.StatusCode)
		}
	})
}

func TestErrorHandler_DomainErrors(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
	}{
		{"not found", domain.ErrNotFound, http.StatusNotFound},
		{"already exists", domain.ErrAlreadyExists, http.StatusConflict},
		{"invalid credentials", domain.ErrInvalidCredentials, http.StatusUnauthorized},
		{"current password mismatch is not a 401", domain.ErrCurrentPasswordMismatch, http.StatusBadRequest},
		{"unauthorized", domain.ErrUnauthorized, http.StatusUnauthorized},
		{"invalid input", domain.ErrInvalidInput, http.StatusBadRequest},
		{"conflict is not a 500", domain.ErrConflict, http.StatusConflict},
		{"payment gateway unavailable is not a 500", domain.ErrPaymentGatewayUnavailable, http.StatusServiceUnavailable},
		{"AI service unavailable is not a 500", domain.ErrAIServiceUnavailable, http.StatusServiceUnavailable},
		{"unknown -> 500", errors.New("boom"), http.StatusInternalServerError},
		{"fiber error passthrough", fiber.NewError(http.StatusTeapot, "tea"), http.StatusTeapot},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := newAppWithErrorHandler()
			app.Get("/", func(c *fiber.Ctx) error { return tc.err })
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			resp, _ := app.Test(req)
			if resp.StatusCode != tc.status {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.status)
			}
			body := decode(t, resp.Body)
			if body.Status != "error" {
				t.Errorf("envelope status = %q", body.Status)
			}
			if body.Code != tc.status {
				t.Errorf("envelope code = %d, want %d", body.Code, tc.status)
			}
		})
	}
}

func TestErrorHandler_WrappedInvalidInput_StripsGenericPrefix(t *testing.T) {
	app := newAppWithErrorHandler()
	app.Get("/", func(c *fiber.Ctx) error {
		return fmt.Errorf("%w: password baru minimal 8 karakter", domain.ErrInvalidInput)
	})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	resp, _ := app.Test(req)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusBadRequest)
	}
	body := decode(t, resp.Body)
	if body.Message != "password baru minimal 8 karakter" {
		t.Fatalf("message = %q, want it stripped of the generic prefix", body.Message)
	}
}

func TestErrorHandler_WrappedConflict_StripsGenericPrefix(t *testing.T) {
	app := newAppWithErrorHandler()
	app.Get("/", func(c *fiber.Ctx) error {
		return fmt.Errorf("%w: you are already subscribed to this plan", domain.ErrConflict)
	})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	resp, _ := app.Test(req)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusConflict)
	}
	body := decode(t, resp.Body)
	if body.Message != "you are already subscribed to this plan" {
		t.Fatalf("message = %q, want it stripped of the generic prefix", body.Message)
	}
}

func TestErrorHandler_PaymentGatewayUnavailable_DoesNotLeakUnderlyingReason(t *testing.T) {
	app := newAppWithErrorHandler()
	app.Get("/", func(c *fiber.Ctx) error {
		return domain.ErrPaymentGatewayUnavailable
	})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	resp, _ := app.Test(req)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusServiceUnavailable)
	}
	body := decode(t, resp.Body)
	if body.Message != domain.ErrPaymentGatewayUnavailable.Error() {
		t.Fatalf("message = %q, want the clean sentinel message", body.Message)
	}
}

func TestSensitiveRateLimiterScopesByClientIPAndIdentifier(t *testing.T) {
	loginRateMu.Lock()
	loginRateBuckets = map[string]loginRateBucket{}
	loginRatePruned = time.Time{}
	loginRateMu.Unlock()

	app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler, EnableTrustedProxyCheck: true, TrustedProxies: []string{"0.0.0.0"}, ProxyHeader: "X-Forwarded-For"})
	app.Post("/forgot", SensitiveRateLimiter(1, time.Minute, time.Minute, "limited"), func(c *fiber.Ctx) error { return c.SendStatus(http.StatusOK) })
	request := func(ip, email string) *http.Response {
		req := httptest.NewRequest(http.MethodPost, "/forgot", strings.NewReader(`{"email":"`+email+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", ip)
		req.RemoteAddr = ip + ":1234"
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	if got := request("10.0.0.1", "one@example.com").StatusCode; got != http.StatusOK {
		t.Fatalf("first request = %d", got)
	}
	if got := request("10.0.0.2", "one@example.com").StatusCode; got != http.StatusOK {
		t.Fatalf("different IP = %d", got)
	}
	if got := request("10.0.0.1", "two@example.com").StatusCode; got != http.StatusOK {
		t.Fatalf("different email = %d", got)
	}
	blocked := request("10.0.0.1", "one@example.com")
	if blocked.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("offending scope = %d", blocked.StatusCode)
	}
	if blocked.Header.Get("Retry-After") == "" {
		t.Fatal("Retry-After missing")
	}
}
