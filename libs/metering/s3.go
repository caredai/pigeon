package metering

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// S3Bucket reads the usage backups in an S3-compatible bucket (AWS S3,
// Cloudflare R2, RustFS, MinIO) with path-style requests signed with AWS
// Signature Version 4. It only lists and downloads objects.
type S3Bucket struct {
	// Endpoint is the service URL, e.g. https://s3.eu-central-1.amazonaws.com
	// or https://<account>.r2.cloudflarestorage.com.
	Endpoint string
	Bucket   string
	// Region signs the requests; R2 takes "auto". Empty means us-east-1.
	Region          string
	AccessKeyID     string
	SecretAccessKey string
	// Client defaults to a client with a 60 s timeout.
	Client *http.Client
	// Now defaults to time.Now.
	Now func() time.Time
}

// List returns the keys under prefix in lexical order.
func (b *S3Bucket) List(ctx context.Context, prefix string) ([]string, error) {
	var keys []string
	token := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		res, err := b.do(ctx, "", q)
		if err != nil {
			return nil, err
		}
		var out struct {
			Contents []struct {
				Key string `xml:"Key"`
			} `xml:"Contents"`
			IsTruncated           bool   `xml:"IsTruncated"`
			NextContinuationToken string `xml:"NextContinuationToken"`
		}
		err = xml.NewDecoder(io.LimitReader(res.Body, 64<<20)).Decode(&out)
		res.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("metering: list %s/%s: %w", b.Bucket, prefix, err)
		}
		for _, c := range out.Contents {
			keys = append(keys, c.Key)
		}
		if !out.IsTruncated || out.NextContinuationToken == "" {
			break
		}
		token = out.NextContinuationToken
	}
	sort.Strings(keys)
	return keys, nil
}

// Get opens an object; the caller closes it.
func (b *S3Bucket) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	res, err := b.do(ctx, key, nil)
	if err != nil {
		return nil, err
	}
	return res.Body, nil
}

// emptySHA256 is the hash of an empty payload.
const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func (b *S3Bucket) do(ctx context.Context, key string, q url.Values) (*http.Response, error) {
	u, err := url.Parse(strings.TrimSuffix(b.Endpoint, "/"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("metering: S3 endpoint %q: not a URL", b.Endpoint)
	}
	u.Path = u.Path + "/" + b.Bucket
	if key != "" {
		u.Path += "/" + key
	}
	u.RawPath = s3EscapePath(u.Path)
	u.RawQuery = canonicalQuery(q)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	now := time.Now
	if b.Now != nil {
		now = b.Now
	}
	region := b.Region
	if region == "" {
		region = "us-east-1"
	}
	signV4(req, b.AccessKeyID, b.SecretAccessKey, region, "s3", emptySHA256, now().UTC())
	hc := b.Client
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	res, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("metering: S3 %s: %w", key, err)
	}
	if res.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 4<<10))
		res.Body.Close()
		err := fmt.Errorf("metering: S3 GET /%s/%s: %s: %s", b.Bucket, key, res.Status, strings.TrimSpace(string(msg)))
		if res.StatusCode == http.StatusNotFound {
			err = errors.Join(err, errObjectNotFound)
		}
		return nil, err
	}
	return res, nil
}

var errObjectNotFound = errors.New("object not found")

// signV4 adds the AWS Signature Version 4 headers to req, whose body
// hashes to payloadHash.
func signV4(req *http.Request, accessKey, secretKey, region, service, payloadHash string, at time.Time) {
	amzDate := at.Format("20060102T150405Z")
	day := at.Format("20060102")
	req.Header.Set("X-Amz-Date", amzDate)
	if service == "s3" {
		req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	}
	host := req.URL.Host
	headers := map[string]string{"host": host}
	for k, v := range req.Header {
		lk := strings.ToLower(k)
		if lk == "x-amz-date" || lk == "x-amz-content-sha256" {
			headers[lk] = strings.TrimSpace(strings.Join(v, ","))
		}
	}
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)
	var ch strings.Builder
	for _, k := range names {
		ch.WriteString(k + ":" + headers[k] + "\n")
	}
	signed := strings.Join(names, ";")
	path := req.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	canonical := strings.Join([]string{req.Method, path, req.URL.RawQuery, ch.String(), signed, payloadHash}, "\n")
	scope := day + "/" + region + "/" + service + "/aws4_request"
	sum := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(sum[:])
	k := hmacSHA256([]byte("AWS4"+secretKey), day)
	k = hmacSHA256(k, region)
	k = hmacSHA256(k, service)
	k = hmacSHA256(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(k, toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+accessKey+"/"+scope+", SignedHeaders="+signed+", Signature="+sig)
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

// canonicalQuery encodes q as SigV4 wants it: keys sorted, RFC 3986
// escaping.
func canonicalQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vs := append([]string(nil), q[k]...)
		sort.Strings(vs)
		for _, v := range vs {
			parts = append(parts, uriEscape(k, true)+"="+uriEscape(v, true))
		}
	}
	return strings.Join(parts, "&")
}

// s3EscapePath escapes every path segment, keeping the slashes.
func s3EscapePath(p string) string {
	return uriEscape(p, false)
}

// uriEscape is SigV4's UriEncode: unreserved characters stay, everything
// else is %XX; "/" stays unless encodeSlash.
func uriEscape(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9', c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		case c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
