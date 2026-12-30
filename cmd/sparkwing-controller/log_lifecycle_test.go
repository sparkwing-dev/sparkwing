package main

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
)

func TestLogLifecycleWarningFitsAMissingAndAnUnreadableRule(t *testing.T) {
	for _, tc := range []struct {
		name, code, cause string
		status            int
	}{
		{"missing rule", "NoSuchLifecycleConfiguration", "has no enabled lifecycle rule", http.StatusNotFound},
		{"refused read", "AccessDenied", "read log lifecycle", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				if _, err := io.WriteString(w, "<Error><Code>"+tc.code+"</Code></Error>"); err != nil {
					t.Error(err)
				}
			}))
			t.Cleanup(server.Close)
			client := s3.New(s3.Options{
				Region: "us-east-1", BaseEndpoint: aws.String(server.URL), UsePathStyle: true,
				Credentials: credentials.NewStaticCredentialsProvider("key", "secret", ""),
			})
			objects, err := blob.NewS3(client, "bucket", "")
			if err != nil {
				t.Fatal(err)
			}
			var logged bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			warnLogLifecycle(t.Context(), objects, nil)
			lines := strings.Split(strings.TrimSuffix(logged.String(), "\n"), "\n")
			if len(lines) != 2 {
				t.Fatalf("warnings = %q, want one for each default retention", lines)
			}
			for _, line := range lines {
				if !strings.Contains(line, `msg="could not confirm the log lifecycle rule; log uploads continue and the maintenance pass deletes logs at their retention age"`) || !strings.Contains(line, tc.cause) {
					t.Errorf("warning = %q, want the unconfirmed rule and %q", line, tc.cause)
				}
			}
		})
	}
}
