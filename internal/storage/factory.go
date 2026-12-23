package storage

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// FromEnv builds a Store from a DGIT_STORE value: "fs:/path", "mem" or "s3".
// The s3 form reads its settings from DGIT_S3_* and creates the bucket if it
// is missing.
func FromEnv(spec string) (Store, error) {
	switch {
	case spec == "mem":
		return NewMemory(), nil
	case strings.HasPrefix(spec, "fs:"):
		p := strings.TrimPrefix(spec, "fs:")
		if p == "" {
			return nil, fmt.Errorf("storage: empty path in %q", spec)
		}
		return NewFS(p)
	case spec == "s3":
		cfg, err := S3ConfigFromEnv()
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		return NewS3EnsureBucket(ctx, cfg)
	default:
		return nil, fmt.Errorf("storage: unknown store spec %q (want fs:/path, mem or s3)", spec)
	}
}
