package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/smithy-go"
	humanize "github.com/dustin/go-humanize"
)

const maxUpload = 256 << 20

var upviaName = regexp.MustCompile(`(?i)^uploads/([a-f0-9]{8})-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}_([^/]+)$`)
var unsafeName = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

type output struct {
	key, contentType string
	encode           convert
}

func plan(r events.S3EventRecord) (output, bool) {
	obj := r.S3.Object
	parts := upviaName.FindStringSubmatch(obj.URLDecodedKey)
	if parts == nil || obj.Size <= 0 || obj.Size > maxUpload || r.EventTime.IsZero() {
		return output{}, false
	}
	ext := path.Ext(parts[2])
	stem := strings.Trim(unsafeName.ReplaceAllString(strings.TrimSuffix(parts[2], ext), "-"), "-")
	if stem == "" {
		stem = "media"
	}
	// Keep the original name readable and distinguish repeated camera filenames.
	base := r.EventTime.UTC().Format("2006-01-02/") + stem[:min(len(stem), 100)] + "-" + strings.ToLower(parts[1])
	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg":
		return output{base + ".avif", "image/avif", avifprocess}, true
	case ".heic", ".heif":
		return output{base + ".jpg", "image/jpeg", heicprocess}, true
	case ".png":
		return output{base + ".webp", "image/webp", losslessWebP}, true
	case ".webp":
		return output{base + ".webp", "image/webp", cwebpprocess}, true
	case ".mov", ".mp4":
		return output{base + ".mp4", "video/mp4", inboxVideo}, true
	}
	return output{}, false
}

func losslessWebP(src, dst string) error {
	p, err := lookPath("cwebp")
	if err != nil {
		return err
	}
	return exec.Command(p, "-lossless", src, "-o", dst).Run()
}

func inboxVideo(src, dst string) error {
	p, err := lookPath("ffmpeg")
	if err != nil {
		return err
	}
	// Accept actual video only, strip metadata and remux MP4 without re-encoding.
	args := []string{"-v", "error", "-nostdin", "-protocol_whitelist", "file", "-f", "mov", "-i", src,
		"-map", "0:V:0", "-map", "0:a:0?", "-map_metadata", "-1", "-movflags", "+faststart"}
	if strings.EqualFold(filepath.Ext(src), ".mp4") {
		args = append(args, "-c", "copy")
	} else {
		args = append(args, "-vf", "scale='min(1920,iw)':'min(1920,ih)':force_original_aspect_ratio=decrease:force_divisible_by=2",
			"-c:v", "libx264", "-pix_fmt", "yuv420p", "-crf", "23", "-c:a", "aac")
	}
	cmd := exec.Command(p, append(args, dst)...)
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func handleInbox(ctx context.Context, event events.S3Event) error {
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return err
	}
	inbox := s3.NewFromConfig(cfg)
	cfg.Region = os.Getenv("PUBLIC_REGION")
	public, topic := s3.NewFromConfig(cfg), sns.NewFromConfig(cfg)
	for _, r := range event.Records {
		dst, ok := plan(r)
		if !ok {
			log.Printf("Skipping unsupported upload %q (%d bytes)", r.S3.Object.URLDecodedKey, r.S3.Object.Size)
			continue
		}
		if err := publishUpload(ctx, inbox, public, topic, r, dst); err != nil {
			return fmt.Errorf("processing %s: %w", dst.key, err)
		}
	}
	return nil
}

func publishUpload(ctx context.Context, inbox, public *s3.Client, topic *sns.Client, r events.S3EventRecord, dst output) error {
	dir, err := os.MkdirTemp("", "upvia-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	obj := r.S3.Object
	src := filepath.Join(dir, "input"+path.Ext(obj.URLDecodedKey))
	out := filepath.Join(dir, "output"+path.Ext(dst.key))
	res, err := inbox.GetObject(ctx, &s3.GetObjectInput{
		Bucket: &r.S3.Bucket.Name, Key: &obj.URLDecodedKey, IfMatch: aws.String(`"` + obj.ETag + `"`),
	})
	if err != nil {
		return err
	}
	defer res.Body.Close()
	f, err := os.Create(src)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(res.Body, obj.Size+1))
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if n != obj.Size {
		return fmt.Errorf("size changed from %d to %d", obj.Size, n)
	}
	if err := dst.encode(src, out); err != nil {
		return err
	}
	encoded, err := os.Open(out)
	if err != nil {
		return err
	}
	defer encoded.Close()
	stat, err := encoded.Stat()
	if err != nil {
		return err
	}
	if stat.Size() == 0 {
		return errors.New("encoder returned an empty file")
	}

	bucket := os.Getenv("PUBLIC_BUCKET")
	_, err = public.PutObject(ctx, &s3.PutObjectInput{
		Bucket: &bucket, Key: &dst.key, Body: encoded, ContentType: &dst.contentType,
		IfNoneMatch: aws.String("*"),
	})
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode() == "PreconditionFailed" {
		log.Printf("Already published %s", dst.key)
		return nil
	}
	if err != nil {
		return err
	}
	msg := fmt.Sprintf("https://%s/%s\n%s → %s", bucket, dst.key, humanize.Bytes(uint64(n)), humanize.Bytes(uint64(stat.Size())))
	log.Print(msg)
	_, err = topic.Publish(ctx, &sns.PublishInput{TopicArn: aws.String(os.Getenv("TOPIC")), Message: &msg})
	return err
}
