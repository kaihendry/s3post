package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"
)

const samplePrefix = "uploads/32B2D59D-9BF0-496E-B7A8-01FF70496FD0_"

func TestUpviaEvent(t *testing.T) {
	var event events.S3Event
	if err := json.Unmarshal([]byte(`{"Records":[{"eventTime":"2026-12-20T00:15:00+01:00","s3":{"object":{"key":"uploads%2F32B2D59D-9BF0-496E-B7A8-01FF70496FD0_My+Photo%23.JPG","size":123}}}]}`), &event); err != nil {
		t.Fatal(err)
	}
	dst, ok := plan(event.Records[0])
	if !ok || dst.key != "2026-12-19/My-Photo-32b2d59d.avif" || dst.contentType != "image/avif" {
		t.Fatalf("unexpected destination %+v", dst)
	}
}

func TestInboxFormats(t *testing.T) {
	r := events.S3EventRecord{EventTime: time.Now()}
	r.S3.Object.Size = maxUpload
	for ext, want := range map[string]string{"HEIC": "image/jpeg", "heif": "image/jpeg", "jpg": "image/avif", "JPEG": "image/avif", "PNG": "image/webp", "webp": "image/webp", "mov": "video/mp4", "MP4": "video/mp4"} {
		r.S3.Object.URLDecodedKey = samplePrefix + "IMG_9362." + ext
		if d, ok := plan(r); !ok || d.contentType != want || d.encode == nil {
			t.Errorf("%s: %+v", ext, d)
		}
	}
	for _, key := range []string{"uploads/upvia-connection-test-123.txt", "uploads/IMG.jpg", samplePrefix + "../abc.mov", samplePrefix + "test.html", samplePrefix + "a.jpg/nested.png"} {
		r.S3.Object.URLDecodedKey = key
		if _, ok := plan(r); ok {
			t.Errorf("accepted %s", key)
		}
	}
	r.S3.Object.URLDecodedKey = samplePrefix + "IMG_9362.jpeg"
	for _, size := range []int64{0, -1, maxUpload + 1} {
		r.S3.Object.Size = size
		if _, ok := plan(r); ok {
			t.Errorf("accepted %d bytes", size)
		}
	}
}

func TestInboxPNG(t *testing.T) {
	if _, err := lookPath("cwebp"); err != nil {
		t.Skip(err)
	}
	src := writePNG(t)
	defer os.Remove(src)
	dst := filepath.Join(t.TempDir(), "out.webp")
	if err := losslessWebP(src, dst); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(dst)
	if err != nil || len(data) < 16 || string(data[8:16]) != "WEBPVP8L" {
		t.Fatal("expected lossless WebP", err)
	}
}

func TestInboxVideo(t *testing.T) {
	p, err := lookPath("ffmpeg")
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "phone.MOV")
	if out, err := exec.Command(p, "-f", "lavfi", "-i", "color=c=blue:size=120x160:duration=1:rate=2", "-c:v", "mpeg4", src).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, name := range []string{"encoded.mp4", "remuxed.mp4"} {
		dst := filepath.Join(dir, name)
		if err := inboxVideo(src, dst); err != nil {
			t.Fatal(err)
		}
		if got, err := resolution(dst); err != nil || got != "120x160" {
			t.Fatalf("got %s %v", got, err)
		}
		src = dst
	}
}
