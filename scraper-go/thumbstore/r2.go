// Package thumbstore uploads downloaded thumbnails to the Cloudflare R2
// bucket. The frontend no longer reads R2 (it hotlinks ehgt.org); the bucket
// is kept as an archive of every cover we have fetched.
package thumbstore

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type Config struct {
	Endpoint        string
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
}

// Configured reports whether every R2 setting is present.
func (c Config) Configured() bool {
	return c.Endpoint != "" && c.Bucket != "" && c.AccessKeyID != "" && c.SecretAccessKey != ""
}

type R2 struct {
	client *s3.Client
	bucket string
}

func NewR2(cfg Config) *R2 {
	client := s3.New(s3.Options{
		BaseEndpoint: aws.String(cfg.Endpoint),
		Region:       "auto",
		Credentials:  credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, ""),
		// R2 rejects the SDK's default flexible checksums on some paths;
		// only send them when an operation requires it.
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	return &R2{client: client, bucket: cfg.Bucket}
}

// Put stores the thumb under its gid (the key layout the existing bucket uses).
func (r *R2) Put(ctx context.Context, gid int64, data []byte) error {
	_, err := r.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      aws.String(r.bucket),
		Key:         aws.String(strconv.FormatInt(gid, 10)),
		Body:        bytes.NewReader(data),
		ContentType: aws.String(http.DetectContentType(data)),
	})
	if err != nil {
		return fmt.Errorf("r2 put gid=%d: %w", gid, err)
	}
	return nil
}
