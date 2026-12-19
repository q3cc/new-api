// Package objectstore keeps chat content in an S3-compatible bucket. Clients
// move the bytes themselves through short-lived signed links; the server signs
// them, checks what arrived, and cleans up.
package objectstore

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// ImmutableCacheControl is set on every content-addressed object: its bytes
// never change under its key.
const ImmutableCacheControl = "private, max-age=31536000, immutable"

// ErrNotFound reports a missing object.
var ErrNotFound = errors.New("object not found")

// ErrTooLarge reports an object larger than the caller allows.
var ErrTooLarge = errors.New("object too large")

// Store is a configured bucket.
type Store struct {
	client  *s3.Client
	presign *s3.PresignClient
	bucket  string
	ttl     time.Duration
}

// SignedRequest is a request a client sends to the bucket as it is: Headers
// were signed and must be sent unchanged.
type SignedRequest struct {
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers,omitempty"`
	ExpiresAt int64             `json:"expires_at"`
}

// ObjectInfo is what the bucket reports about a stored object.
type ObjectInfo struct {
	Size int64
	// ChecksumSHA256 is the hex SHA-256 the object was uploaded with, or ""
	// when the bucket does not report it.
	ChecksumSHA256 string
	LastModified   time.Time
}

// ObjectVersion is one stored version of an object. VersionId is "" when the
// bucket does not list versions.
type ObjectVersion struct {
	Key          string
	VersionId    string
	LastModified time.Time
	Latest       bool
}

var (
	currentMu    sync.Mutex
	currentKey   string
	currentStore *Store
)

// Current is the bucket for active background tasks. Turning off object
// storage pauses them without cutting off reads of already migrated rows.
func Current() *Store {
	if !operation_setting.GetObjectStorageSetting().Enabled {
		return nil
	}
	return ReadStore()
}

// ReadStore resolves the bucket for an existing object independently of
// where new writes go. A rollback must retain the bucket configuration.
func ReadStore() *Store {
	settings := operation_setting.GetObjectStorageSetting()
	accessKeyID, secret := settings.ObjectStorageCredentials()
	endpoint := strings.TrimRight(strings.TrimSpace(settings.Endpoint), "/")
	bucket := strings.TrimSpace(settings.Bucket)
	if endpoint == "" || bucket == "" || accessKeyID == "" || secret == "" {
		return nil
	}
	region := strings.TrimSpace(settings.Region)
	if region == "" {
		region = "us-east-1"
	}
	ttl := time.Duration(max(settings.PresignTTLSeconds, 60)) * time.Second
	key := strings.Join([]string{endpoint, region, bucket, accessKeyID, secret, fmt.Sprint(settings.PathStyle), ttl.String()}, "\x00")

	currentMu.Lock()
	defer currentMu.Unlock()
	if currentStore != nil && currentKey == key {
		return currentStore
	}
	currentStore = New(endpoint, region, bucket, accessKeyID, secret, settings.PathStyle, ttl)
	currentKey = key
	return currentStore
}

// SyncStore returns the bucket when chat sync content lives there.
func SyncStore() *Store {
	if !operation_setting.GetObjectStorageSetting().SyncEnabled {
		return nil
	}
	return Current()
}

// PlaygroundStore returns the bucket when playground messages live there.
func PlaygroundStore() *Store {
	if !operation_setting.GetObjectStorageSetting().PlaygroundEnabled {
		return nil
	}
	return Current()
}

// New builds a store for one bucket.
func New(endpoint, region, bucket, accessKeyID, secret string, pathStyle bool, ttl time.Duration) *Store {
	client := s3.New(s3.Options{
		Region:       region,
		BaseEndpoint: aws.String(endpoint),
		UsePathStyle: pathStyle,
		Credentials:  credentials.NewStaticCredentialsProvider(accessKeyID, secret, ""),
		// Only the checksums this package sets: S3-compatible stores reject
		// the SDK's default CRC trailers, and signed links cannot carry them.
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
		HTTPClient:                 &http.Client{Timeout: 60 * time.Second},
	})
	return &Store{client: client, presign: s3.NewPresignClient(client), bucket: bucket, ttl: ttl}
}

// TTL is how long a signed link stays valid.
func (s *Store) TTL() time.Duration { return s.ttl }

// PresignPut signs an upload of exactly size bytes whose SHA-256 is sha256Hex.
// The bucket refuses any other length or content.
func (s *Store) PresignPut(ctx context.Context, key string, size int64, sha256Hex, contentType, contentEncoding string) (SignedRequest, error) {
	sum, err := hex.DecodeString(sha256Hex)
	if err != nil || len(sum) != 32 {
		return SignedRequest{}, errors.New("invalid sha256")
	}
	input := &s3.PutObjectInput{
		Bucket:         aws.String(s.bucket),
		Key:            aws.String(key),
		ContentLength:  aws.Int64(size),
		ChecksumSHA256: aws.String(base64.StdEncoding.EncodeToString(sum)),
		ContentType:    aws.String(contentType),
		CacheControl:   aws.String(ImmutableCacheControl),
	}
	if contentEncoding != "" {
		input.ContentEncoding = aws.String(contentEncoding)
	}
	request, err := s.presign.PresignPutObject(ctx, input, func(options *s3.PresignOptions) {
		options.Expires = s.ttl
		options.Presigner = headerPresigner{inner: options.Presigner}
	})
	if err != nil {
		return SignedRequest{}, err
	}
	return signedRequest(request.Method, request.URL, request.SignedHeader, time.Now().Add(s.ttl).Unix()), nil
}

// PresignGet signs a download. The signing time is rounded down to the TTL
// window, so the same object signs to the same link within a window and a
// browser can answer a repeat open from its cache.
func (s *Store) PresignGet(ctx context.Context, key string) (SignedRequest, error) {
	window := windowStart(time.Now(), s.ttl)
	request, err := s.presign.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	}, func(options *s3.PresignOptions) {
		options.Expires = 2 * s.ttl
		options.Presigner = headerPresigner{inner: options.Presigner, signingTime: window}
	})
	if err != nil {
		return SignedRequest{}, err
	}
	return signedRequest(request.Method, request.URL, request.SignedHeader, window.Add(2*s.ttl).Unix()), nil
}

// windowStart is the start of the TTL window holding now.
func windowStart(now time.Time, ttl time.Duration) time.Time {
	return now.Truncate(ttl)
}

// headerPresigner keeps x-amz-* values, such as the upload checksum, as
// signed headers the client must send rather than query parameters, and
// signs at signingTime when it is set.
type headerPresigner struct {
	inner       s3.HTTPPresignerV4
	signingTime time.Time
}

func (p headerPresigner) PresignHTTP(ctx context.Context, credentials aws.Credentials, r *http.Request, payloadHash string, service string, region string, signingTime time.Time, optFns ...func(*v4.SignerOptions)) (string, http.Header, error) {
	if !p.signingTime.IsZero() {
		signingTime = p.signingTime
	}
	optFns = append(optFns, func(options *v4.SignerOptions) { options.DisableHeaderHoisting = true })
	return p.inner.PresignHTTP(ctx, credentials, r, payloadHash, service, region, signingTime, optFns...)
}

func signedRequest(method, url string, header http.Header, expiresAt int64) SignedRequest {
	headers := map[string]string{}
	for name, values := range header {
		if strings.EqualFold(name, "Host") || len(values) == 0 {
			continue
		}
		headers[name] = values[0]
	}
	return SignedRequest{Method: method, URL: url, Headers: headers, ExpiresAt: expiresAt}
}

// Head reports an object's size and upload checksum.
func (s *Store) Head(ctx context.Context, key string) (ObjectInfo, error) {
	output, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket:       aws.String(s.bucket),
		Key:          aws.String(key),
		ChecksumMode: types.ChecksumModeEnabled,
	})
	if err != nil {
		if isNotFound(err) {
			return ObjectInfo{}, ErrNotFound
		}
		return ObjectInfo{}, err
	}
	info := ObjectInfo{Size: aws.ToInt64(output.ContentLength), LastModified: aws.ToTime(output.LastModified)}
	if checksum := aws.ToString(output.ChecksumSHA256); checksum != "" {
		if sum, err := base64.StdEncoding.DecodeString(checksum); err == nil && len(sum) == 32 {
			info.ChecksumSHA256 = hex.EncodeToString(sum)
		}
	}
	return info, nil
}

// Verify checks that key holds an object of size bytes whose SHA-256, when
// the bucket reports it, is sha256Hex. A missing object is ErrNotFound.
func (s *Store) Verify(ctx context.Context, key string, size int64, sha256Hex string) error {
	info, err := s.Head(ctx, key)
	if err != nil {
		return err
	}
	if info.Size != size {
		return fmt.Errorf("object size %d, want %d", info.Size, size)
	}
	if info.ChecksumSHA256 != "" && !strings.EqualFold(info.ChecksumSHA256, sha256Hex) {
		return errors.New("object checksum mismatch")
	}
	return nil
}

// Get reads an object of at most maxBytes bytes, as stored.
func (s *Store) Get(ctx context.Context, key string, maxBytes int64) ([]byte, error) {
	output, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	if err != nil {
		if isNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	defer output.Body.Close()
	data, err := io.ReadAll(io.LimitReader(output.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, ErrTooLarge
	}
	return data, nil
}

// Put stores data under key, for content the server writes itself.
func (s *Store) Put(ctx context.Context, key string, data []byte, sha256Hex, contentType, contentEncoding string) error {
	sum, err := hex.DecodeString(sha256Hex)
	if err != nil || len(sum) != 32 {
		return errors.New("invalid sha256")
	}
	input := &s3.PutObjectInput{
		Bucket:         aws.String(s.bucket),
		Key:            aws.String(key),
		Body:           bytes.NewReader(data),
		ContentLength:  aws.Int64(int64(len(data))),
		ChecksumSHA256: aws.String(base64.StdEncoding.EncodeToString(sum)),
		ContentType:    aws.String(contentType),
		CacheControl:   aws.String(ImmutableCacheControl),
	}
	if contentEncoding != "" {
		input.ContentEncoding = aws.String(contentEncoding)
	}
	_, err = s.client.PutObject(ctx, input)
	return err
}

// DeleteKeys removes objects with all of their versions and delete markers,
// so nothing of them can be restored from a versioned bucket. A bucket that
// cannot list versions loses the current objects only. Missing objects are
// not an error.
func (s *Store) DeleteKeys(ctx context.Context, keys []string) error {
	var identifiers []types.ObjectIdentifier
	for _, key := range keys {
		keyVersions, err := s.keyVersions(ctx, key)
		if err != nil {
			if !versionsUnsupported(err) {
				return err
			}
			keyVersions = nil
		}
		// A listing that misses the key, such as one that lags behind a new
		// upload, must not leave the current object in place.
		if len(keyVersions) == 0 {
			keyVersions = []types.ObjectIdentifier{{Key: aws.String(key)}}
		}
		identifiers = append(identifiers, keyVersions...)
	}
	return s.deleteIdentifiers(ctx, identifiers)
}

// keyVersions lists every version and delete marker of exactly key; keys that
// merely start with key are left out.
func (s *Store) keyVersions(ctx context.Context, key string) ([]types.ObjectIdentifier, error) {
	var identifiers []types.ObjectIdentifier
	input := &s3.ListObjectVersionsInput{Bucket: aws.String(s.bucket), Prefix: aws.String(key)}
	for {
		page, err := s.client.ListObjectVersions(ctx, input)
		if err != nil {
			return nil, err
		}
		for _, version := range page.Versions {
			if aws.ToString(version.Key) == key {
				identifiers = append(identifiers, types.ObjectIdentifier{Key: version.Key, VersionId: version.VersionId})
			}
		}
		for _, marker := range page.DeleteMarkers {
			if aws.ToString(marker.Key) == key {
				identifiers = append(identifiers, types.ObjectIdentifier{Key: marker.Key, VersionId: marker.VersionId})
			}
		}
		if !aws.ToBool(page.IsTruncated) {
			return identifiers, nil
		}
		input.KeyMarker, input.VersionIdMarker = page.NextKeyMarker, page.NextVersionIdMarker
	}
}

// DeletePrefix removes every object under prefix with all of its versions and
// delete markers, so nothing of it can be restored from a versioned bucket.
// A bucket that cannot list versions falls back to the current objects.
func (s *Store) DeletePrefix(ctx context.Context, prefix string) error {
	if strings.TrimSpace(prefix) == "" || !strings.HasSuffix(prefix, "/") {
		return errors.New("prefix must end with /")
	}
	err := s.deletePrefixVersions(ctx, prefix)
	if err == nil || !versionsUnsupported(err) {
		return err
	}
	paginator := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: aws.String(s.bucket), Prefix: aws.String(prefix)})
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return err
		}
		identifiers := make([]types.ObjectIdentifier, 0, len(page.Contents))
		for _, object := range page.Contents {
			identifiers = append(identifiers, types.ObjectIdentifier{Key: object.Key})
		}
		if err := s.deleteIdentifiers(ctx, identifiers); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) deletePrefixVersions(ctx context.Context, prefix string) error {
	input := &s3.ListObjectVersionsInput{Bucket: aws.String(s.bucket), Prefix: aws.String(prefix)}
	for {
		page, err := s.client.ListObjectVersions(ctx, input)
		if err != nil {
			return err
		}
		identifiers := make([]types.ObjectIdentifier, 0, len(page.Versions)+len(page.DeleteMarkers))
		for _, version := range page.Versions {
			identifiers = append(identifiers, types.ObjectIdentifier{Key: version.Key, VersionId: version.VersionId})
		}
		for _, marker := range page.DeleteMarkers {
			identifiers = append(identifiers, types.ObjectIdentifier{Key: marker.Key, VersionId: marker.VersionId})
		}
		if err := s.deleteIdentifiers(ctx, identifiers); err != nil {
			return err
		}
		if !aws.ToBool(page.IsTruncated) {
			return nil
		}
		input.KeyMarker, input.VersionIdMarker = page.NextKeyMarker, page.NextVersionIdMarker
	}
}

// ListVersions lists the stored versions under prefix, delete markers left
// out. A bucket that cannot list versions reports its current objects.
func (s *Store) ListVersions(ctx context.Context, prefix string) ([]ObjectVersion, error) {
	var versions []ObjectVersion
	input := &s3.ListObjectVersionsInput{Bucket: aws.String(s.bucket), Prefix: aws.String(prefix)}
	for {
		page, err := s.client.ListObjectVersions(ctx, input)
		if err != nil {
			if versionsUnsupported(err) {
				return s.listCurrent(ctx, prefix)
			}
			return nil, err
		}
		for _, version := range page.Versions {
			versions = append(versions, ObjectVersion{
				Key:          aws.ToString(version.Key),
				VersionId:    aws.ToString(version.VersionId),
				LastModified: aws.ToTime(version.LastModified),
				Latest:       aws.ToBool(version.IsLatest),
			})
		}
		if !aws.ToBool(page.IsTruncated) {
			return versions, nil
		}
		input.KeyMarker, input.VersionIdMarker = page.NextKeyMarker, page.NextVersionIdMarker
	}
}

func (s *Store) listCurrent(ctx context.Context, prefix string) ([]ObjectVersion, error) {
	var versions []ObjectVersion
	paginator := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: aws.String(s.bucket), Prefix: aws.String(prefix)})
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, object := range page.Contents {
			versions = append(versions, ObjectVersion{Key: aws.ToString(object.Key), LastModified: aws.ToTime(object.LastModified), Latest: true})
		}
	}
	return versions, nil
}

// DeleteVersions removes exactly the listed versions: a version stored after
// the listing stays. Without a version id the current object goes.
func (s *Store) DeleteVersions(ctx context.Context, versions []ObjectVersion) error {
	identifiers := make([]types.ObjectIdentifier, 0, len(versions))
	for _, version := range versions {
		identifier := types.ObjectIdentifier{Key: aws.String(version.Key)}
		if version.VersionId != "" {
			identifier.VersionId = aws.String(version.VersionId)
		}
		identifiers = append(identifiers, identifier)
	}
	return s.deleteIdentifiers(ctx, identifiers)
}

// versionsUnsupported reports a bucket that cannot list versions, so callers
// fall back to the current objects. Credentials without s3:ListBucketVersions
// get AccessDenied; then old versions of a versioned bucket stay behind.
func versionsUnsupported(err error) bool {
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.ErrorCode() {
	case "NotImplemented", "MethodNotAllowed":
		return true
	case "AccessDenied":
		common.SysLog(common.LogText("object storage cannot list object versions (access denied), so old versions could not be removed"))
		return true
	}
	return false
}

// deleteIdentifiers deletes in batches of the 1000 objects S3 allows.
func (s *Store) deleteIdentifiers(ctx context.Context, identifiers []types.ObjectIdentifier) error {
	for len(identifiers) > 0 {
		batch := identifiers[:min(len(identifiers), 1000)]
		identifiers = identifiers[len(batch):]
		output, err := s.client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
			Bucket: aws.String(s.bucket),
			Delete: &types.Delete{Objects: batch, Quiet: aws.Bool(true)},
		}, func(options *s3.Options) {
			options.APIOptions = append(options.APIOptions, func(stack *middleware.Stack) error {
				return stack.Build.Add(contentMD5{}, middleware.After)
			})
		})
		if err != nil {
			return err
		}
		for _, failure := range output.Errors {
			if aws.ToString(failure.Code) == "NoSuchKey" {
				continue
			}
			return fmt.Errorf("delete %s: %s", aws.ToString(failure.Key), aws.ToString(failure.Code))
		}
	}
	return nil
}

// contentMD5 sets Content-MD5 from the serialized body. S3 and many
// S3-compatible stores require it on DeleteObjects, and the SDK only sends a
// CRC32 checksum there.
type contentMD5 struct{}

func (contentMD5) ID() string { return "ObjectStoreContentMD5" }

func (contentMD5) HandleBuild(ctx context.Context, in middleware.BuildInput, next middleware.BuildHandler) (middleware.BuildOutput, middleware.Metadata, error) {
	request, ok := in.Request.(*smithyhttp.Request)
	if !ok {
		return middleware.BuildOutput{}, middleware.Metadata{}, fmt.Errorf("unexpected request type %T", in.Request)
	}
	hash := md5.New()
	if stream := request.GetStream(); stream != nil {
		if _, err := io.Copy(hash, stream); err != nil {
			return middleware.BuildOutput{}, middleware.Metadata{}, err
		}
		if err := request.RewindStream(); err != nil {
			return middleware.BuildOutput{}, middleware.Metadata{}, err
		}
	}
	request.Header.Set("Content-MD5", base64.StdEncoding.EncodeToString(hash.Sum(nil)))
	return next.HandleBuild(ctx, in)
}

// HeadBucket checks that the bucket is reachable with these credentials.
func (s *Store) HeadBucket(ctx context.Context) error {
	_, err := s.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(s.bucket)})
	return err
}

func isNotFound(err error) bool {
	var notFound *types.NotFound
	var noSuchKey *types.NoSuchKey
	if errors.As(err, &notFound) || errors.As(err, &noSuchKey) {
		return true
	}
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && (apiErr.ErrorCode() == "NotFound" || apiErr.ErrorCode() == "NoSuchKey")
}
