package storage

import (
	"bytes"
	"container/list"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/muriloscolari/attendancemanager/api/internal/config"
	_ "golang.org/x/image/bmp"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

const (
	maxCacheBytes = 64 * 1024 * 1024
	maxCacheItems = 500
	maxLogoDim    = 1200
	// Limites de decodificação: impedem "bombas de descompressão" (arquivo
	// pequeno que declara dimensões enormes e esgota a memória do processo).
	maxInputDim   = 10000
	maxLogoPixels = 25_000_000
)

type cacheEntry struct {
	data        []byte
	contentType string
	elem        *list.Element
}

type Service struct {
	s3Client  *s3.Client
	presigner *s3.PresignClient
	bucket    string
	basePath  string

	mu         sync.RWMutex
	cache      map[string]cacheEntry
	cacheOrder *list.List
	cacheBytes int64
}

func New(ctx context.Context, cfg config.Config) (*Service, error) {
	s := &Service{
		bucket:     cfg.B2BucketName,
		basePath:   cfg.StorageBasePath,
		cache:      make(map[string]cacheEntry),
		cacheOrder: list.New(),
	}

	_ = os.MkdirAll(filepath.Join(cfg.StorageBasePath, cfg.PartyLogosFolder), 0o750)
	_ = os.MkdirAll(filepath.Join(cfg.StorageBasePath, cfg.PaymentQRCodesFolder), 0o750)

	if cfg.B2KeyID != "" && cfg.B2AppKey != "" && cfg.B2BucketName != "" && cfg.B2EndpointURL != "" {
		awsCfg, err := awsconfig.LoadDefaultConfig(ctx,
			awsconfig.WithRegion("us-east-005"),
			awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(cfg.B2KeyID, cfg.B2AppKey, "")),
		)
		if err != nil {
			return nil, fmt.Errorf("load aws config: %w", err)
		}
		client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
			o.BaseEndpoint = aws.String(cfg.B2EndpointURL)
			o.UsePathStyle = true
		})
		s.s3Client = client
		s.presigner = s3.NewPresignClient(client)
	}

	return s, nil
}

func (s *Service) Upload(ctx context.Context, key string, data []byte, contentType string) error {
	if s.s3Client != nil {
		_, err := s.s3Client.PutObject(ctx, &s3.PutObjectInput{
			Bucket:      aws.String(s.bucket),
			Key:         aws.String(key),
			Body:        bytes.NewReader(data),
			ContentType: aws.String(contentType),
		})
		if err != nil {
			return err
		}
		s.cacheSet(key, data, contentType)
		return nil
	}

	localPath, err := s.safeLocalPath(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(localPath), 0o750); err != nil {
		return err
	}
	return os.WriteFile(localPath, data, 0o600)
}

func (s *Service) Get(ctx context.Context, key string) ([]byte, string, error) {
	if entry, ok := s.cacheGet(key); ok {
		return entry.data, entry.contentType, nil
	}

	localPath, err := s.safeLocalPath(key)
	if err == nil {
		if data, readErr := os.ReadFile(localPath); readErr == nil { //nolint:gosec // localPath is validated by safeLocalPath
			ct := detectImageContentType(localPath)
			return data, ct, nil
		}
	}

	if s.s3Client == nil {
		return nil, "", os.ErrNotExist
	}

	out, err := s.s3Client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = out.Body.Close() }()

	data, err := io.ReadAll(io.LimitReader(out.Body, 10*1024*1024))
	if err != nil {
		return nil, "", err
	}
	ct := aws.ToString(out.ContentType)
	if ct == "" {
		ct = detectImageContentType(key)
	}
	s.cacheSet(key, data, ct)
	return data, ct, nil
}

func (s *Service) Delete(ctx context.Context, key string) error {
	s.cacheDelete(key)
	if localPath, err := s.safeLocalPath(key); err == nil {
		_ = os.Remove(localPath)
	}
	if s.s3Client != nil {
		_, err := s.s3Client.DeleteObject(ctx, &s3.DeleteObjectInput{
			Bucket: aws.String(s.bucket),
			Key:    aws.String(key),
		})
		return err
	}
	return nil
}

func (s *Service) PresignedURL(ctx context.Context, key string, expiration time.Duration) (string, error) {
	if s.presigner == nil {
		return "", errors.New("s3 not configured")
	}
	res, err := s.presigner.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	}, s3.WithPresignExpires(expiration))
	if err != nil {
		return "", err
	}
	return res.URL, nil
}

// CompressAndValidateImage decodes, resizes if larger than 1200px, and re-encodes as PNG or JPEG.
func CompressAndValidateImage(raw []byte) ([]byte, string, string, error) {
	// Lê apenas o cabeçalho para validar dimensões ANTES de decodificar os
	// pixels. image.Decode alocaria W*H*4 bytes com base no cabeçalho — um PNG
	// minúsculo com dimensões gigantes derrubaria o processo por OOM.
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, "", "", fmt.Errorf("invalid image: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 ||
		cfg.Width > maxInputDim || cfg.Height > maxInputDim ||
		int64(cfg.Width)*int64(cfg.Height) > maxLogoPixels {
		return nil, "", "", errors.New("imagem com dimensões excessivas")
	}

	img, format, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, "", "", fmt.Errorf("invalid image: %w", err)
	}

	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w > maxLogoDim || h > maxLogoDim {
		var newW, newH int
		if w >= h {
			newW = maxLogoDim
			newH = max(1, h*maxLogoDim/w)
		} else {
			newH = maxLogoDim
			newW = max(1, w*maxLogoDim/h)
		}
		dst := image.NewRGBA(image.Rect(0, 0, newW, newH))
		xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, bounds, xdraw.Over, nil)
		img = dst
	}

	var buf bytes.Buffer
	if format == "png" || format == "webp" {
		if err := png.Encode(&buf, img); err != nil {
			return nil, "", "", err
		}
		return buf.Bytes(), "png", "image/png", nil
	}

	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		return nil, "", "", err
	}
	return buf.Bytes(), "jpg", "image/jpeg", nil
}

func (s *Service) safeLocalPath(key string) (string, error) {
	if strings.Contains(key, "..") || strings.ContainsRune(key, '\\') || strings.ContainsRune(key, '\x00') {
		return "", errors.New("invalid path")
	}
	clean := filepath.Clean(key)
	full := filepath.Join(s.basePath, clean)
	rel, err := filepath.Rel(s.basePath, full)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", errors.New("path escapes base")
	}
	return full, nil
}

func detectImageContentType(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	default:
		return "application/octet-stream"
	}
}

func (s *Service) CacheGet(key string) ([]byte, string, bool) {
	if s == nil {
		return nil, "", false
	}
	e, ok := s.cacheGet(key)
	return e.data, e.contentType, ok
}

func (s *Service) CacheSet(key string, data []byte, contentType string) {
	if s == nil {
		return
	}
	s.cacheSet(key, data, contentType)
}

func (s *Service) cacheGet(key string) (cacheEntry, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.cache[key]
	return e, ok
}

func (s *Service) cacheSet(key string, data []byte, contentType string) {
	size := int64(len(data))
	if size > maxCacheBytes {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache == nil {
		s.cache = make(map[string]cacheEntry)
	}
	if s.cacheOrder == nil {
		s.cacheOrder = list.New()
	}
	var elem *list.Element
	if old, exists := s.cache[key]; exists {
		s.cacheBytes -= int64(len(old.data))
		elem = old.elem
		if elem != nil {
			s.cacheOrder.MoveToBack(elem)
		} else {
			elem = s.cacheOrder.PushBack(key)
		}
	} else {
		elem = s.cacheOrder.PushBack(key)
	}
	s.cache[key] = cacheEntry{data: data, contentType: contentType, elem: elem}
	s.cacheBytes += size

	for (s.cacheBytes > maxCacheBytes || len(s.cache) > maxCacheItems) && s.cacheOrder.Len() > 0 {
		front := s.cacheOrder.Front()
		s.cacheOrder.Remove(front)
		oldest, _ := front.Value.(string)
		if entry, ok := s.cache[oldest]; ok {
			s.cacheBytes -= int64(len(entry.data))
			delete(s.cache, oldest)
		}
	}
}

func (s *Service) cacheDelete(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.cache[key]; ok {
		s.cacheBytes -= int64(len(old.data))
		if old.elem != nil && s.cacheOrder != nil {
			s.cacheOrder.Remove(old.elem)
		}
		delete(s.cache, key)
	}
}
