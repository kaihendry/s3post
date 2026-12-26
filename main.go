package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path"
	"strings"
	"syscall"
	"time"

	"github.com/apex/gateway/v2"
	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/smithy-go"
)

const (
	sessionCookieName     = "session"
	cookieMaxAge          = 365 * 24 * 3600 // 1 year
	presignExpiry         = 5 * time.Minute
	maxNotifyBodySize     = 1 << 20 // 1 MiB
	immutableCacheControl = "public, max-age=31536000, immutable"
)

// S3upload is the payload sent to SNS to trigger background media processing.
type S3upload struct {
	Key         string `json:"Key"`
	URL         string `json:"URL"`
	Bucket      string `json:"Bucket"`
	ContentType string `json:"ContentType"`
}

// Presigner signs S3 PutObject requests.
type Presigner interface {
	PresignPutObject(ctx context.Context, params *s3.PutObjectInput, optFns ...func(*s3.PresignOptions)) (*v4.PresignedHTTPRequest, error)
}

// ObjectChecker checks whether an object exists in S3.
type ObjectChecker interface {
	HeadObject(ctx context.Context, params *s3.HeadObjectInput, optFns ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
}

// Publisher publishes messages to SNS.
type Publisher interface {
	Publish(ctx context.Context, params *sns.PublishInput, optFns ...func(*sns.Options)) (*sns.PublishOutput, error)
}

//go:embed static
var staticFiles embed.FS

var defaultViews = template.Must(template.ParseFS(staticFiles, "static/*.tmpl"))

type server struct {
	password    string
	bucket      string
	notifyTopic string
	isLambda    bool
	presigner   Presigner
	checker     ObjectChecker
	publisher   Publisher
	logger      *slog.Logger
	views       *template.Template
	now         func() time.Time
}

func newServer(password, bucket, notifyTopic string, isLambda bool, presigner Presigner, checker ObjectChecker, publisher Publisher, logger *slog.Logger) *server {
	if logger == nil {
		logger = slog.Default()
	}
	return &server{
		password:    password,
		bucket:      bucket,
		notifyTopic: notifyTopic,
		isLambda:    isLambda,
		presigner:   presigner,
		checker:     checker,
		publisher:   publisher,
		logger:      logger,
		views:       defaultViews,
		now:         time.Now,
	}
}

func main() {
	_, isLambda := os.LookupEnv("AWS_LAMBDA_FUNCTION_NAME")
	logger := newLogger(isLambda)
	slog.SetDefault(logger)

	password := os.Getenv("PASSWORD")
	if password == "" {
		logger.Error("PASSWORD environment variable must be defined")
		os.Exit(1)
	}

	bucket := os.Getenv("BUCKET")
	if bucket == "" {
		logger.Warn("BUCKET environment variable is not set; uploads will fail")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	awsCfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		logger.Error("failed to load AWS config", "error", err)
		os.Exit(1)
	}

	s3Client := s3.NewFromConfig(awsCfg)
	srv := newServer(
		password,
		bucket,
		os.Getenv("NOTIFY_TOPIC"),
		isLambda,
		s3.NewPresignClient(s3Client),
		s3Client,
		sns.NewFromConfig(awsCfg),
		logger,
	)

	handler, err := srv.routes()
	if err != nil {
		logger.Error("failed to configure routes", "error", err)
		os.Exit(1)
	}

	if isLambda {
		if err := gateway.ListenAndServe("", handler); err != nil {
			logger.Error("lambda gateway error", "error", err)
			os.Exit(1)
		}
		return
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	httpServer := &http.Server{
		Addr:              ":" + port,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			logger.Error("graceful shutdown error", "error", err)
		}
	}()

	logger.Info("listening", "addr", "http://localhost:"+port, "bucket", bucket)
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("server error", "error", err)
		os.Exit(1)
	}
}

func newLogger(jsonFormat bool) *slog.Logger {
	if jsonFormat {
		return slog.New(slog.NewJSONHandler(os.Stderr, nil))
	}
	return slog.New(slog.NewTextHandler(os.Stderr, nil))
}

func (s *server) routes() (http.Handler, error) {
	staticSub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		return nil, fmt.Errorf("create static sub FS: %w", err)
	}

	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(staticSub)))
	mux.HandleFunc("GET /{$}", s.requirePageAuth(s.handleIndex))
	mux.HandleFunc("GET /password", s.handlePasswordPrompt)
	mux.HandleFunc("POST /setpassword", s.handleSetPassword)
	mux.HandleFunc("GET /presign", s.requireAPIAuth(s.handlePresign))
	mux.HandleFunc("GET /status", s.requireAPIAuth(s.handleStatus))
	mux.HandleFunc("POST /notify", s.requireAPIAuth(s.handleNotify))
	return mux, nil
}

func (s *server) authToken() string {
	mac := hmac.New(sha256.New, []byte(s.password))
	mac.Write([]byte("s3post-session-v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *server) authenticated(r *http.Request) bool {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return false
	}
	return hmac.Equal([]byte(c.Value), []byte(s.authToken()))
}

func (s *server) requirePageAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.authenticated(r) {
			http.Redirect(w, r, "/password", http.StatusFound)
			return
		}
		next(w, r)
	}
}

func (s *server) requireAPIAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.authenticated(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func (s *server) isHTTPS(r *http.Request) bool {
	return s.isLambda || r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *server) renderTemplate(w http.ResponseWriter, status int, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.views.ExecuteTemplate(w, name, data); err != nil {
		s.logger.Error("failed to render template", "template", name, "error", err)
	}
}

func (s *server) handlePasswordPrompt(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, http.StatusOK, "passwordprompt.tmpl", nil)
}

func (s *server) handleSetPassword(w http.ResponseWriter, r *http.Request) {
	submitted := r.FormValue("password")
	if subtle.ConstantTimeCompare([]byte(submitted), []byte(s.password)) != 1 {
		s.logger.Warn("invalid password attempt", "remote", r.RemoteAddr)
		s.renderTemplate(w, http.StatusUnauthorized, "passwordprompt.tmpl", map[string]string{
			"Error": "Incorrect password. Please try again.",
		})
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    s.authToken(),
		Path:     "/",
		MaxAge:   cookieMaxAge,
		HttpOnly: true,
		Secure:   s.isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *server) handleIndex(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, http.StatusOK, "index.tmpl", map[string]string{
		"BUCKET": s.bucket,
	})
}

func validateUploadKey(key, today string) error {
	prefix := today + "/"
	if !strings.HasPrefix(key, prefix) {
		return fmt.Errorf("key must start with today's date prefix (%s)", prefix)
	}
	name := strings.TrimPrefix(key, prefix)
	if name == "" {
		return errors.New("key must include a filename")
	}
	if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return errors.New("filename must not contain path separators or '..'")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return errors.New("filename contains invalid control characters")
		}
	}
	return nil
}

// cacheControlForKey returns "no-cache" for extensions that TranscodeFunction
// replaces or re-encodes, so CloudFront does not cache the raw upload for a year.
func cacheControlForKey(key string) string {
	switch strings.ToLower(path.Ext(key)) {
	case ".mov", ".jpg", ".jpeg", ".heic", ".png", ".webp":
		return "no-cache"
	default:
		return immutableCacheControl
	}
}

// handlePresign returns a presigned PUT URL for a given S3 key.
// The key must start with today's UTC date prefix (YYYY-MM-DD/).
func (s *server) handlePresign(w http.ResponseWriter, r *http.Request) {
	if s.bucket == "" {
		s.logger.Error("BUCKET environment variable is not configured")
		http.Error(w, "bucket is not configured", http.StatusInternalServerError)
		return
	}

	key := r.URL.Query().Get("key")
	today := s.now().UTC().Format("2006-01-02")
	if err := validateUploadKey(key, today); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	cacheControl := cacheControlForKey(key)
	input := &s3.PutObjectInput{
		Bucket:       aws.String(s.bucket),
		Key:          aws.String(key),
		CacheControl: aws.String(cacheControl),
	}
	if ct := strings.TrimSpace(r.URL.Query().Get("contentType")); ct != "" {
		input.ContentType = aws.String(ct)
	}

	req, err := s.presigner.PresignPutObject(r.Context(), input, s3.WithPresignExpires(presignExpiry))
	if err != nil {
		s.logger.Error("presigning PUT failed", "key", key, "error", err)
		http.Error(w, "failed to presign upload URL", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]string{
		"url":          req.URL,
		"cacheControl": cacheControl,
	}); err != nil {
		s.logger.Error("encoding presign response failed", "error", err)
	}
}

// handleStatus reports whether a key exists in S3 (used by the UI to poll
// for transcoded outputs without polluting CloudFront's 404 cache).
func (s *server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if s.bucket == "" {
		http.Error(w, "bucket is not configured", http.StatusInternalServerError)
		return
	}

	key := r.URL.Query().Get("key")
	today := s.now().UTC().Format("2006-01-02")
	if err := validateUploadKey(key, today); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	_, err := s.checker.HeadObject(r.Context(), &s3.HeadObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	ready := true
	if err != nil {
		var apiErr smithy.APIError
		if errors.As(err, &apiErr) && (apiErr.ErrorCode() == "NotFound" || apiErr.ErrorCode() == "NoSuchKey" || apiErr.ErrorCode() == "404") {
			ready = false
		} else {
			s.logger.Error("head object failed", "key", key, "error", err)
			http.Error(w, "failed to check object status", http.StatusInternalServerError)
			return
		}
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]bool{"ready": ready}); err != nil {
		s.logger.Error("encoding status response failed", "error", err)
	}
}

func (s *server) handleNotify(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxNotifyBodySize)

	var upload S3upload
	if err := json.NewDecoder(r.Body).Decode(&upload); err != nil {
		http.Error(w, "invalid JSON payload", http.StatusBadRequest)
		return
	}
	if upload.Key == "" {
		http.Error(w, "missing Key", http.StatusBadRequest)
		return
	}
	if upload.Bucket == "" {
		upload.Bucket = s.bucket
	}

	reqLog := s.logger.With(
		"reqid", r.Header.Get("X-Request-Id"),
		"ua", r.Header.Get("User-Agent"),
		"key", upload.Key,
	)
	reqLog.Info("parsed upload notification")

	if s.notifyTopic == "" {
		reqLog.Warn("NOTIFY_TOPIC environment variable is not configured")
		http.Error(w, "notification topic is not configured", http.StatusInternalServerError)
		return
	}

	uploadJSON, err := json.MarshalIndent(upload, "", "   ")
	if err != nil {
		reqLog.Error("failed to marshal upload JSON", "error", err)
		http.Error(w, "failed to serialize notification", http.StatusInternalServerError)
		return
	}

	result, err := s.publisher.Publish(r.Context(), &sns.PublishInput{
		TopicArn: aws.String(s.notifyTopic),
		Message:  aws.String(string(uploadJSON)),
	})
	if err != nil {
		reqLog.Error("failed to publish SNS notification", "error", err)
		http.Error(w, "failed to send notification", http.StatusInternalServerError)
		return
	}

	reqLog.Info("sent SNS notification", "messageId", aws.ToString(result.MessageId))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprint(w, aws.ToString(result.MessageId))
}
