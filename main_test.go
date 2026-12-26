package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/smithy-go"
)

type fakePresigner struct {
	gotInput *s3.PutObjectInput
	url      string
	err      error
}

func (f *fakePresigner) PresignPutObject(_ context.Context, params *s3.PutObjectInput, _ ...func(*s3.PresignOptions)) (*v4.PresignedHTTPRequest, error) {
	f.gotInput = params
	if f.err != nil {
		return nil, f.err
	}
	return &v4.PresignedHTTPRequest{URL: f.url}, nil
}

type fakeChecker struct {
	gotInput *s3.HeadObjectInput
	err      error
}

func (f *fakeChecker) HeadObject(_ context.Context, params *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	f.gotInput = params
	if f.err != nil {
		return nil, f.err
	}
	return &s3.HeadObjectOutput{}, nil
}

type fakePublisher struct {
	gotInput  *sns.PublishInput
	messageID string
	err       error
}

func (f *fakePublisher) Publish(_ context.Context, params *sns.PublishInput, _ ...func(*sns.Options)) (*sns.PublishOutput, error) {
	f.gotInput = params
	if f.err != nil {
		return nil, f.err
	}
	return &sns.PublishOutput{MessageId: aws.String(f.messageID)}, nil
}

func newTestServer(t *testing.T, presigner Presigner, checker ObjectChecker, publisher Publisher, topic string) (*server, http.Handler) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := newServer("testpw", "s.natalian.org", topic, false, presigner, checker, publisher, logger)
	srv.now = func() time.Time {
		return time.Date(2026, 3, 27, 12, 0, 0, 0, time.UTC)
	}
	handler, err := srv.routes()
	if err != nil {
		t.Fatalf("routes() error = %v", err)
	}
	return srv, handler
}

func TestPasswordPrompt(t *testing.T) {
	_, handler := newTestServer(t, nil, nil, nil, "")
	req := httptest.NewRequest(http.MethodGet, "/password", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `action="/setpassword"`) {
		t.Error("expected login form in response")
	}
}

func TestSetPassword_WrongPassword(t *testing.T) {
	_, handler := newTestServer(t, nil, nil, nil, "")
	req := httptest.NewRequest(http.MethodPost, "/setpassword", strings.NewReader("password=wrong"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", w.Code)
	}
	if len(w.Result().Cookies()) != 0 {
		t.Error("expected no session cookie on wrong password")
	}
	if !strings.Contains(w.Body.String(), "Incorrect password") {
		t.Error("expected error message in response")
	}
}

func TestSetPassword_CorrectPassword(t *testing.T) {
	srv, handler := newTestServer(t, nil, nil, nil, "")
	req := httptest.NewRequest(http.MethodPost, "/setpassword", strings.NewReader("password=testpw"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Forwarded-Proto", "https")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusSeeOther {
		t.Errorf("expected 303, got %d", w.Code)
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected 1 cookie, got %d", len(cookies))
	}
	c := cookies[0]
	if c.Name != sessionCookieName || c.Value != srv.authToken() {
		t.Errorf("unexpected cookie: %+v", c)
	}
	if c.Value == "testpw" {
		t.Error("cookie must not store plaintext password")
	}
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" {
		t.Errorf("cookie missing security attributes: %+v", c)
	}
}

func TestHandleIndex_Auth(t *testing.T) {
	srv, handler := newTestServer(t, nil, nil, nil, "")

	t.Run("no cookie redirects to /password", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusFound || w.Header().Get("Location") != "/password" {
			t.Errorf("expected 302 to /password, got %d (%s)", w.Code, w.Header().Get("Location"))
		}
	})

	t.Run("wrong cookie redirects to /password", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "bogus"})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusFound {
			t.Errorf("expected 302, got %d", w.Code)
		}
	})

	t.Run("valid cookie renders form with bucket and progress", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: srv.authToken()})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", w.Code)
		}
		body := w.Body.String()
		if !strings.Contains(body, "s.natalian.org") {
			t.Error("expected bucket name in response")
		}
		if !strings.Contains(body, `<progress id="progress"`) {
			t.Error("expected progress element in response")
		}
	})

	t.Run("unknown path returns 404", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/does-not-exist", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: srv.authToken()})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Errorf("expected 404, got %d", w.Code)
		}
	})
}

func TestHandlePresign(t *testing.T) {
	presigner := &fakePresigner{url: "https://s3.example.com/signed"}
	srv, handler := newTestServer(t, presigner, nil, nil, "")

	t.Run("unauthenticated returns 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/presign?key=2026-03-27/photo.jpg", nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("expected 401, got %d", w.Code)
		}
	})

	badKeys := []string{
		"",
		"2026-03-26/photo.jpg",
		"2026-03-27/",
		"2026-03-27/../secret.jpg",
		"2026-03-27/sub/photo.jpg",
	}
	for _, key := range badKeys {
		t.Run("rejects invalid key "+key, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/presign?key="+key, nil)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: srv.authToken()})
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != http.StatusBadRequest {
				t.Errorf("key %q: expected 400, got %d", key, w.Code)
			}
		})
	}

	t.Run("valid key returns presigned URL with no-cache for transcoded media", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/presign?key=2026-03-27/photo.jpg&contentType=image/jpeg", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: srv.authToken()})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
		}
		var resp map[string]string
		if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if resp["url"] != presigner.url {
			t.Errorf("expected %q, got %q", presigner.url, resp["url"])
		}
		if resp["cacheControl"] != "no-cache" {
			t.Errorf("expected no-cache for jpg, got %q", resp["cacheControl"])
		}
		if aws.ToString(presigner.gotInput.Key) != "2026-03-27/photo.jpg" {
			t.Errorf("unexpected signed key: %s", aws.ToString(presigner.gotInput.Key))
		}
		if aws.ToString(presigner.gotInput.ContentType) != "image/jpeg" {
			t.Errorf("unexpected signed content type: %s", aws.ToString(presigner.gotInput.ContentType))
		}
		if aws.ToString(presigner.gotInput.CacheControl) != "no-cache" {
			t.Errorf("unexpected signed cache control: %s", aws.ToString(presigner.gotInput.CacheControl))
		}
	})

	t.Run("pass-through mp4 gets immutable cache control", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/presign?key=2026-03-27/clip.mp4&contentType=video/mp4", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: srv.authToken()})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
		}
		if aws.ToString(presigner.gotInput.CacheControl) != immutableCacheControl {
			t.Errorf("expected %q, got %q", immutableCacheControl, aws.ToString(presigner.gotInput.CacheControl))
		}
	})
}

func TestHandleStatus(t *testing.T) {
	t.Run("unauthenticated returns 401", func(t *testing.T) {
		_, handler := newTestServer(t, nil, &fakeChecker{}, nil, "")
		req := httptest.NewRequest(http.MethodGet, "/status?key=2026-03-27/clip.mp4", nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("expected 401, got %d", w.Code)
		}
	})

	t.Run("not found returns ready=false", func(t *testing.T) {
		checker := &fakeChecker{err: &smithy.GenericAPIError{Code: "NotFound", Message: "Not Found"}}
		srv, handler := newTestServer(t, nil, checker, nil, "")
		req := httptest.NewRequest(http.MethodGet, "/status?key=2026-03-27/clip.mp4", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: srv.authToken()})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", w.Code)
		}
		var resp map[string]bool
		if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if resp["ready"] {
			t.Error("expected ready=false")
		}
	})

	t.Run("existing object returns ready=true", func(t *testing.T) {
		checker := &fakeChecker{}
		srv, handler := newTestServer(t, nil, checker, nil, "")
		req := httptest.NewRequest(http.MethodGet, "/status?key=2026-03-27/clip.mp4", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: srv.authToken()})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", w.Code)
		}
		var resp map[string]bool
		if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if !resp["ready"] {
			t.Error("expected ready=true")
		}
	})
}

func TestHandleNotify(t *testing.T) {
	t.Run("unauthenticated returns 401", func(t *testing.T) {
		_, handler := newTestServer(t, nil, nil, nil, "arn:aws:sns:ap-southeast-1:123:topic")
		req := httptest.NewRequest(http.MethodPost, "/notify", strings.NewReader(`{"Key":"2026-03-27/pole.jpeg"}`))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("expected 401, got %d", w.Code)
		}
	})

	t.Run("invalid JSON returns 400", func(t *testing.T) {
		srv, handler := newTestServer(t, nil, nil, nil, "arn:aws:sns:ap-southeast-1:123:topic")
		req := httptest.NewRequest(http.MethodPost, "/notify", strings.NewReader("not json"))
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: srv.authToken()})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("expected 400, got %d", w.Code)
		}
	})

	t.Run("missing Key returns 400", func(t *testing.T) {
		srv, handler := newTestServer(t, nil, nil, nil, "arn:aws:sns:ap-southeast-1:123:topic")
		req := httptest.NewRequest(http.MethodPost, "/notify", strings.NewReader(`{"Bucket":"s.natalian.org"}`))
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: srv.authToken()})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("expected 400, got %d", w.Code)
		}
	})

	t.Run("unset NOTIFY_TOPIC returns 500", func(t *testing.T) {
		srv, handler := newTestServer(t, nil, nil, nil, "")
		body := `{"Key":"2026-03-27/pole.jpeg","URL":"https://s.natalian.org/2026-03-27/pole.jpeg","Bucket":"s.natalian.org","ContentType":"image/jpeg"}`
		req := httptest.NewRequest(http.MethodPost, "/notify", strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: srv.authToken()})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusInternalServerError {
			t.Errorf("expected 500, got %d", w.Code)
		}
	})

	t.Run("valid payload publishes to SNS", func(t *testing.T) {
		pub := &fakePublisher{messageID: "msg-123"}
		topic := "arn:aws:sns:ap-southeast-1:123:topic"
		srv, handler := newTestServer(t, nil, nil, pub, topic)
		body := `{"Key":"2026-03-27/pole.jpeg","URL":"https://s.natalian.org/2026-03-27/pole.jpeg","Bucket":"s.natalian.org","ContentType":"image/jpeg"}`
		req := httptest.NewRequest(http.MethodPost, "/notify", strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: srv.authToken()})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
		}
		if w.Body.String() != "msg-123" {
			t.Errorf("expected message ID msg-123, got %q", w.Body.String())
		}
		if aws.ToString(pub.gotInput.TopicArn) != topic {
			t.Errorf("unexpected topic ARN: %s", aws.ToString(pub.gotInput.TopicArn))
		}
	})
}

func TestStaticAssets(t *testing.T) {
	_, handler := newTestServer(t, nil, nil, nil, "")
	req := httptest.NewRequest(http.MethodGet, "/static/main.js", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("expected 200 for /static/main.js, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "XMLHttpRequest") {
		t.Error("expected XMLHttpRequest progress upload logic in main.js")
	}
}
