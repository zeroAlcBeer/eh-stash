//go:build integration

package thumbstore

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// Round-trips one object against the real bucket: PUT through Put, check
// the stored Content-Type, then delete it.
func TestR2PutRoundTrip(t *testing.T) {
	cfg := Config{
		Endpoint:        os.Getenv("R2_ENDPOINT"),
		Bucket:          os.Getenv("R2_BUCKET"),
		AccessKeyID:     os.Getenv("R2_ACCESS_KEY_ID"),
		SecretAccessKey: os.Getenv("R2_SECRET_ACCESS_KEY"),
	}
	if !cfg.Configured() {
		t.Skip("R2_* not set, skipping integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	store := NewR2(cfg)
	// Gallery gids are positive; a negative key can never collide with one.
	const gid int64 = -1
	key := aws.String("-1")
	webp := []byte("RIFF\x00\x00\x00\x00WEBPVP8 ")
	if err := store.Put(ctx, gid, webp); err != nil {
		t.Fatalf("Put: %v", err)
	}
	defer store.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(cfg.Bucket), Key: key})

	head, err := store.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(cfg.Bucket), Key: key})
	if err != nil {
		t.Fatalf("HeadObject: %v", err)
	}
	if got := aws.ToString(head.ContentType); got != "image/webp" {
		t.Errorf("ContentType = %q, want image/webp", got)
	}
}
