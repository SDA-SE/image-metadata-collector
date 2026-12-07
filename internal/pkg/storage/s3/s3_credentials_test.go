package s3

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests cover uploads without a configured S3 endpoint. The collector
// then uses the default credential chain of the AWS SDK, as it does in a cluster.

const (
	testBucket   = "test-bucket"
	testFileName = "output.json"
)

// isolateAWSEnvironment removes AWS settings of the machine that runs the tests.
func isolateAWSEnvironment(t *testing.T) {
	t.Helper()

	for _, name := range []string{
		"AWS_PROFILE",
		"AWS_DEFAULT_PROFILE",
		"AWS_REGION",
		"AWS_DEFAULT_REGION",
		"AWS_ACCESS_KEY_ID",
		"AWS_SECRET_ACCESS_KEY",
		"AWS_SESSION_TOKEN",
		"AWS_WEB_IDENTITY_TOKEN_FILE",
		"AWS_ROLE_ARN",
		"AWS_ROLE_SESSION_NAME",
		"AWS_CONTAINER_CREDENTIALS_FULL_URI",
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
		"AWS_ENDPOINT_URL",
		"AWS_ENDPOINT_URL_S3",
		"AWS_ENDPOINT_URL_STS",
	} {
		t.Setenv(name, "")
	}

	configDir := t.TempDir()
	for name, file := range map[string]string{
		"AWS_CONFIG_FILE":             "config",
		"AWS_SHARED_CREDENTIALS_FILE": "credentials",
	} {
		path := filepath.Join(configDir, file)
		require.NoError(t, os.WriteFile(path, nil, 0600))
		t.Setenv(name, path)
	}
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
}

// recordedRequests collects the requests a test server receives.
type recordedRequests struct {
	mu       sync.Mutex
	requests []*http.Request
}

func (r *recordedRequests) add(request *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, request)
}

func (r *recordedRequests) all() []*http.Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*http.Request(nil), r.requests...)
}

// startFakeS3 starts an S3 server with one bucket and makes the AWS SDK use it.
func startFakeS3(t *testing.T) (*s3mem.Backend, *recordedRequests) {
	t.Helper()

	backend := s3mem.New()
	createTestBucket(t, backend, testBucket)
	s3Handler := gofakes3.New(backend).Server()

	recorded := &recordedRequests{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		recorded.add(request)
		s3Handler.ServeHTTP(w, request)
	}))
	t.Cleanup(server.Close)
	t.Setenv("AWS_ENDPOINT_URL_S3", server.URL)

	return backend, recorded
}

func uploadedContent(t *testing.T, backend *s3mem.Backend) string {
	t.Helper()

	object, err := backend.GetObject(testBucket, testFileName, nil)
	require.NoError(t, err)
	content, err := io.ReadAll(object.Contents)
	require.NoError(t, err)

	return string(content)
}

func newClientWithoutEndpoint(t *testing.T) *s3Client {
	t.Helper()

	client, err := NewS3(&S3Config{S3BucketName: testBucket, S3Region: "eu-central-1"}, testFileName)
	require.NoError(t, err)

	return client
}

func TestS3Client_Write_UsesCredentialsFromEnvironment(t *testing.T) {
	isolateAWSEnvironment(t)
	backend, s3Requests := startFakeS3(t)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIAENVIRONMENT")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "environment-secret")
	content := []byte(`{"images":["example"]}`)

	written, err := newClientWithoutEndpoint(t).Write(content)

	require.NoError(t, err)
	assert.Equal(t, len(content), written)
	assert.Equal(t, string(content), uploadedContent(t, backend))
	requests := s3Requests.all()
	require.NotEmpty(t, requests)
	for _, request := range requests {
		assert.Contains(t, request.Header.Get("Authorization"), "Credential=AKIAENVIRONMENT/")
		assert.Contains(t, request.Header.Get("Authorization"), "/eu-central-1/s3/aws4_request")
		assert.Empty(t, request.Header.Get("X-Amz-Security-Token"))
	}
}

func TestS3Client_Write_AssumesRoleWithWebIdentityToken(t *testing.T) {
	isolateAWSEnvironment(t)
	backend, s3Requests := startFakeS3(t)

	var stsForms []url.Values
	var stsMu sync.Mutex
	stsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if err := request.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		stsMu.Lock()
		stsForms = append(stsForms, request.PostForm)
		stsMu.Unlock()

		w.Header().Set("Content-Type", "text/xml")
		_, _ = io.WriteString(w, `<AssumeRoleWithWebIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
  <AssumeRoleWithWebIdentityResult>
    <Credentials>
      <AccessKeyId>ASIAWEBIDENTITY</AccessKeyId>
      <SecretAccessKey>web-identity-secret</SecretAccessKey>
      <SessionToken>web-identity-session-token</SessionToken>
      <Expiration>2099-01-01T00:00:00Z</Expiration>
    </Credentials>
    <AssumedRoleUser>
      <Arn>arn:aws:sts::123456789012:assumed-role/collector/session</Arn>
      <AssumedRoleId>AROAEXAMPLE:session</AssumedRoleId>
    </AssumedRoleUser>
  </AssumeRoleWithWebIdentityResult>
  <ResponseMetadata>
    <RequestId>test-request</RequestId>
  </ResponseMetadata>
</AssumeRoleWithWebIdentityResponse>`)
	}))
	t.Cleanup(stsServer.Close)

	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("service-account-token"), 0600))
	t.Setenv("AWS_ENDPOINT_URL_STS", stsServer.URL)
	t.Setenv("AWS_WEB_IDENTITY_TOKEN_FILE", tokenFile)
	t.Setenv("AWS_ROLE_ARN", "arn:aws:iam::123456789012:role/collector")
	content := []byte(`{"images":["example"]}`)

	written, err := newClientWithoutEndpoint(t).Write(content)

	require.NoError(t, err)
	assert.Equal(t, len(content), written)
	assert.Equal(t, string(content), uploadedContent(t, backend))

	stsMu.Lock()
	defer stsMu.Unlock()
	require.Len(t, stsForms, 1)
	assert.Equal(t, "AssumeRoleWithWebIdentity", stsForms[0].Get("Action"))
	assert.Equal(t, "arn:aws:iam::123456789012:role/collector", stsForms[0].Get("RoleArn"))
	assert.Equal(t, "service-account-token", stsForms[0].Get("WebIdentityToken"))

	requests := s3Requests.all()
	require.NotEmpty(t, requests)
	for _, request := range requests {
		assert.Contains(t, request.Header.Get("Authorization"), "Credential=ASIAWEBIDENTITY/")
		assert.Equal(t, "web-identity-session-token", request.Header.Get("X-Amz-Security-Token"))
	}
}

func TestS3Client_Write_ReturnsErrorWithoutCredentials(t *testing.T) {
	isolateAWSEnvironment(t)
	backend, s3Requests := startFakeS3(t)

	written, err := newClientWithoutEndpoint(t).Write([]byte(`{"images":["example"]}`))

	require.Error(t, err)
	assert.Zero(t, written)
	assert.Empty(t, s3Requests.all())
	_, err = backend.GetObject(testBucket, testFileName, nil)
	assert.Error(t, err)
}
