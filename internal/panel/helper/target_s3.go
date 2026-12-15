package helper

import (
	"context"
	"errors"
	"io"
	"path"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"meow/internal/panel/helper/rpc"
)

type s3Target struct {
	c      *minio.Client
	bucket string
	prefix string // "" or "a/b/"
}

type unverifiedPut struct{ error }

func (e unverifiedPut) Unwrap() error { return e.error }

func newS3Target(spec rpc.TargetSpec) (Target, error) {
	lookup := minio.BucketLookupDNS
	if spec.PathStyle {
		lookup = minio.BucketLookupPath
	}
	c, err := minio.New(spec.Endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(spec.AccessKey, spec.SecretKey, ""),
		Secure:       !spec.Insecure,
		Region:       spec.Region,
		BucketLookup: lookup,
	})
	if err != nil {
		return nil, tokenErr(rpc.CodeRemoteFailed)
	}
	t := &s3Target{c: c, bucket: spec.Bucket}
	if spec.Prefix != "" {
		t.prefix = spec.Prefix + "/"
	}
	return t, nil
}

func (t *s3Target) Close() error { return nil }

func (t *s3Target) key(name string) (string, error) {
	if !remoteName.MatchString(name) {
		return "", errf(rpc.CodeInvalidArgs, "invalid remote name")
	}
	return t.prefix + name, nil
}

// mapS3Err reduces an S3 failure to a fixed token.
func mapS3Err(ctx context.Context, err error) *rpc.Error {
	var er minio.ErrorResponse
	if errors.As(err, &er) {
		switch er.Code {
		case "AccessDenied", "AllAccessDisabled", "AccountProblem":
			return tokenErr(rpc.CodeNoPermission)
		case "InvalidAccessKeyId", "SignatureDoesNotMatch", "InvalidToken", "ExpiredToken", "AuthorizationHeaderMalformed":
			return tokenErr(rpc.CodeAuthFailed)
		case "NoSuchBucket":
			return tokenErr(rpc.CodeNoBucket)
		case "NoSuchKey", "NotFound":
			return tokenErr(rpc.CodeNotFound)
		}
		switch er.StatusCode {
		case 401:
			return tokenErr(rpc.CodeAuthFailed)
		case 403:
			return tokenErr(rpc.CodeNoPermission)
		case 404:
			return tokenErr(rpc.CodeNotFound)
		}
		return tokenErr(rpc.CodeRemoteFailed)
	}
	return mapNetErr(ctx, err)
}

func (t *s3Target) Put(ctx context.Context, name string, r io.Reader, size int64) error {
	k, err := t.key(name)
	if err != nil {
		return err
	}
	if _, err := t.c.PutObject(ctx, t.bucket, k, r, size, minio.PutObjectOptions{ContentType: "application/octet-stream"}); err != nil {
		return mapS3Err(ctx, err)
	}
	st, err := t.c.StatObject(ctx, t.bucket, k, minio.StatObjectOptions{})
	if err != nil {
		return unverifiedPut{mapS3Err(ctx, err)}
	}
	if st.Size != size {
		return unverifiedPut{tokenErr(rpc.CodeChecksum)}
	}
	return nil
}

func (t *s3Target) List(ctx context.Context) ([]RemoteObject, error) {
	var out []RemoteObject
	for o := range t.c.ListObjects(ctx, t.bucket, minio.ListObjectsOptions{Prefix: t.prefix}) {
		if o.Err != nil {
			return nil, mapS3Err(ctx, o.Err)
		}
		// Only direct children of the prefix.
		if n := strings.TrimPrefix(o.Key, t.prefix); n != "" && !strings.Contains(n, "/") && path.Base(o.Key) == n {
			out = append(out, RemoteObject{Name: n, Size: o.Size})
		}
	}
	return out, nil
}

func (t *s3Target) Get(ctx context.Context, name string) (io.ReadCloser, error) {
	k, err := t.key(name)
	if err != nil {
		return nil, err
	}
	// GetObject is lazy: stat first so a missing object is reported now.
	if _, err := t.c.StatObject(ctx, t.bucket, k, minio.StatObjectOptions{}); err != nil {
		return nil, mapS3Err(ctx, err)
	}
	o, err := t.c.GetObject(ctx, t.bucket, k, minio.GetObjectOptions{})
	if err != nil {
		return nil, mapS3Err(ctx, err)
	}
	return &s3Reader{o: o, ctx: ctx}, nil
}

type s3Reader struct {
	o   *minio.Object
	ctx context.Context
}

func (r *s3Reader) Read(p []byte) (int, error) {
	n, err := r.o.Read(p)
	if err != nil && err != io.EOF {
		err = mapS3Err(r.ctx, err)
	}
	return n, err
}
func (r *s3Reader) Close() error { return r.o.Close() }

func (t *s3Target) Delete(ctx context.Context, name string) error {
	k, err := t.key(name)
	if err != nil {
		return err
	}
	// S3 deletes are idempotent; report a missing object like SFTP does.
	if _, err := t.c.StatObject(ctx, t.bucket, k, minio.StatObjectOptions{}); err != nil {
		return mapS3Err(ctx, err)
	}
	if err := t.c.RemoveObject(ctx, t.bucket, k, minio.RemoveObjectOptions{}); err != nil {
		return mapS3Err(ctx, err)
	}
	return nil
}
