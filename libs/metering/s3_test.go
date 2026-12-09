package metering

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestSignV4 checks the signature against the get-vanilla case of AWS's
// Signature Version 4 test suite.
func TestSignV4(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "https://example.amazonaws.com/", nil)
	signV4(req, "AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", "us-east-1", "service", emptySHA256,
		time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;x-amz-date, Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"
	if got := req.Header.Get("Authorization"); got != want {
		t.Fatalf("Authorization\n got %s\nwant %s", got, want)
	}
}

func TestS3Bucket(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=ak/") {
			http.Error(w, "unsigned", http.StatusForbidden)
			return
		}
		switch {
		case r.URL.Path == "/usage" && r.URL.Query().Get("continuation-token") == "":
			if r.URL.Query().Get("prefix") != "proxy/year=2026/" {
				t.Errorf("prefix %q", r.URL.Query().Get("prefix"))
			}
			fmt.Fprint(w, `<ListBucketResult><Contents><Key>proxy/year=2026/b</Key></Contents><IsTruncated>true</IsTruncated><NextContinuationToken>t+1</NextContinuationToken></ListBucketResult>`)
		case r.URL.Path == "/usage":
			fmt.Fprint(w, `<ListBucketResult><Contents><Key>proxy/year=2026/a</Key></Contents><IsTruncated>false</IsTruncated></ListBucketResult>`)
		case r.URL.EscapedPath() == "/usage/proxy/year%3D2026/hour%3D11/11%3A21%3A00Z_a.ndjson.gz":
			fmt.Fprint(w, "data")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	b := &S3Bucket{Endpoint: srv.URL, Bucket: "usage", AccessKeyID: "ak", SecretAccessKey: "sk"}
	keys, err := b.List(t.Context(), "proxy/year=2026/")
	if err != nil || strings.Join(keys, ",") != "proxy/year=2026/a,proxy/year=2026/b" {
		t.Fatalf("list: %v %v", keys, err)
	}
	rc, err := b.Get(t.Context(), "proxy/year=2026/hour=11/11:21:00Z_a.ndjson.gz")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(rc)
	rc.Close()
	if string(data) != "data" {
		t.Fatalf("get: %q", data)
	}
	if _, err := b.Get(t.Context(), "missing"); err == nil {
		t.Fatal("missing object read")
	}
	if q := canonicalQuery(url.Values{"prefix": {"a b/c"}, "list-type": {"2"}}); q != "list-type=2&prefix=a%20b%2Fc" {
		t.Fatalf("query %s", q)
	}
}
