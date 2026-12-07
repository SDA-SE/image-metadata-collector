package git

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	goGit "github.com/go-git/go-git/v5"
	gitConfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const outputFileName = "output.json"

// writePrivateKey writes an unencrypted RSA key in PEM format to a temporary file.
func writePrivateKey(t *testing.T) (string, *rsa.PrivateKey) {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	keyFile := filepath.Join(t.TempDir(), "id_rsa")
	keyPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	require.NoError(t, os.WriteFile(keyFile, keyPEM, 0600))

	return keyFile, key
}

// writeInvalidPrivateKey writes a file that exists but holds no key.
func writeInvalidPrivateKey(t *testing.T) string {
	t.Helper()

	keyFile := filepath.Join(t.TempDir(), "id_rsa")
	require.NoError(t, os.WriteFile(keyFile, []byte("not a private key"), 0600))

	return keyFile
}

// newRemote creates a bare repository with one commit and returns its path.
// A path is a valid Git URL, so the tests need no Git server.
func newRemote(t *testing.T) string {
	t.Helper()

	remoteDir := filepath.Join(t.TempDir(), "remote.git")
	_, err := goGit.PlainInit(remoteDir, true)
	require.NoError(t, err)

	seedDir := t.TempDir()
	seed, err := goGit.PlainInit(seedDir, false)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(filepath.Join(seedDir, "README.md"), []byte("seed"), 0600))
	worktree, err := seed.Worktree()
	require.NoError(t, err)
	_, err = worktree.Add("README.md")
	require.NoError(t, err)
	_, err = worktree.Commit("initial commit", &goGit.CommitOptions{
		Author: &object.Signature{Name: "seed", When: time.Now()},
	})
	require.NoError(t, err)

	_, err = seed.CreateRemote(&gitConfig.RemoteConfig{Name: "origin", URLs: []string{remoteDir}})
	require.NoError(t, err)
	require.NoError(t, seed.Push(&goGit.PushOptions{}))

	return remoteDir
}

// remoteCommits returns the commits of the remote repository, newest first.
func remoteCommits(t *testing.T, remoteDir string) []*object.Commit {
	t.Helper()

	repository, err := goGit.PlainOpen(remoteDir)
	require.NoError(t, err)
	commitIter, err := repository.Log(&goGit.LogOptions{})
	require.NoError(t, err)

	var commits []*object.Commit
	require.NoError(t, commitIter.ForEach(func(commit *object.Commit) error {
		commits = append(commits, commit)
		return nil
	}))

	return commits
}

func fileContent(t *testing.T, commit *object.Commit, name string) string {
	t.Helper()

	file, err := commit.File(name)
	require.NoError(t, err)
	content, err := file.Contents()
	require.NoError(t, err)

	return content
}

// newWriterInWorkingDirectory clones the remote into an empty working directory.
// This is what the collector does when --git-directory is not set.
func newWriterInWorkingDirectory(t *testing.T, remoteDir string) io.Writer {
	t.Helper()

	keyFile, _ := writePrivateKey(t)
	t.Chdir(t.TempDir())

	writer, err := NewGit(&GitConfig{GitUrl: remoteDir, GitPrivateKeyFile: keyFile}, outputFileName)
	require.NoError(t, err)

	return writer
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

// stubDefaultTransport replaces the transport GetGithubToken sends its request with.
func stubDefaultTransport(t *testing.T, transport http.RoundTripper) {
	t.Helper()

	original := http.DefaultTransport
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = original })
}

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestNewGit_ReturnsErrorWithoutUrl(t *testing.T) {
	keyFile, _ := writePrivateKey(t)

	writer, err := NewGit(&GitConfig{GitPrivateKeyFile: keyFile}, outputFileName)

	require.EqualError(t, err, "missing git Url")
	assert.Nil(t, writer)
}

func TestNewGit_ReturnsErrorWhenPrivateKeyFileIsMissing(t *testing.T) {
	cfg := &GitConfig{
		GitUrl:            newRemote(t),
		GitDirectory:      filepath.Join(t.TempDir(), "clone"),
		GitPrivateKeyFile: filepath.Join(t.TempDir(), "missing"),
	}

	writer, err := NewGit(cfg, outputFileName)

	require.ErrorIs(t, err, os.ErrNotExist)
	assert.Nil(t, writer)
	assert.NoDirExists(t, cfg.GitDirectory)
}

func TestNewGit_ReturnsErrorWhenPrivateKeyIsInvalid(t *testing.T) {
	cfg := &GitConfig{
		GitUrl:            newRemote(t),
		GitDirectory:      filepath.Join(t.TempDir(), "clone"),
		GitPrivateKeyFile: writeInvalidPrivateKey(t),
	}

	writer, err := NewGit(cfg, outputFileName)

	require.Error(t, err)
	assert.Nil(t, writer)
	assert.NoDirExists(t, cfg.GitDirectory)
}

func TestNewGit_ReturnsErrorWhenGithubTokenCannotBeCreated(t *testing.T) {
	stubDefaultTransport(t, roundTripFunc(func(request *http.Request) (*http.Response, error) {
		t.Errorf("unexpected request to %s", request.URL)
		return jsonResponse(http.StatusInternalServerError, "{}"), nil
	}))
	cfg := &GitConfig{
		GitUrl:               "github.com/example/repository.git",
		GitDirectory:         filepath.Join(t.TempDir(), "clone"),
		GitPrivateKeyFile:    writeInvalidPrivateKey(t),
		GithubAppId:          12345,
		GithubInstallationId: 67890,
	}

	writer, err := NewGit(cfg, outputFileName)

	require.Error(t, err)
	assert.Nil(t, writer)
	assert.NoDirExists(t, cfg.GitDirectory)
}

func TestNewGit_ReturnsErrorWhenRepositoryCannotBeCloned(t *testing.T) {
	keyFile, _ := writePrivateKey(t)
	cfg := &GitConfig{
		GitUrl:            filepath.Join(t.TempDir(), "missing.git"),
		GitDirectory:      filepath.Join(t.TempDir(), "clone"),
		GitPrivateKeyFile: keyFile,
	}

	writer, err := NewGit(cfg, outputFileName)

	require.Error(t, err)
	assert.Nil(t, writer)
}

func TestNewGit_ClonesRepositoryIntoDirectory(t *testing.T) {
	keyFile, _ := writePrivateKey(t)
	cfg := &GitConfig{
		GitUrl:            newRemote(t),
		GitDirectory:      filepath.Join(t.TempDir(), "clone"),
		GitPrivateKeyFile: keyFile,
	}

	writer, err := NewGit(cfg, outputFileName)

	require.NoError(t, err)
	require.NotNil(t, writer)
	content, err := os.ReadFile(filepath.Join(cfg.GitDirectory, "README.md"))
	require.NoError(t, err)
	assert.Equal(t, "seed", string(content))
}

func TestNewGit_ReplacesExistingDirectory(t *testing.T) {
	keyFile, _ := writePrivateKey(t)
	cfg := &GitConfig{
		GitUrl:            newRemote(t),
		GitDirectory:      filepath.Join(t.TempDir(), "clone"),
		GitPrivateKeyFile: keyFile,
	}
	staleFile := filepath.Join(cfg.GitDirectory, "stale.txt")
	require.NoError(t, os.MkdirAll(cfg.GitDirectory, 0700))
	require.NoError(t, os.WriteFile(staleFile, []byte("stale"), 0600))

	_, err := NewGit(cfg, outputFileName)

	require.NoError(t, err)
	assert.NoFileExists(t, staleFile)
	assert.FileExists(t, filepath.Join(cfg.GitDirectory, "README.md"))
}

func TestGit_Write_CommitsAndPushesFile(t *testing.T) {
	remoteDir := newRemote(t)
	writer := newWriterInWorkingDirectory(t, remoteDir)
	content := []byte(`{"images":["example"]}`)

	written, err := writer.Write(content)

	require.NoError(t, err)
	assert.Equal(t, len(content), written)
	commits := remoteCommits(t, remoteDir)
	require.Len(t, commits, 2)
	assert.Equal(t, "example go-git commit", commits[0].Message)
	assert.Equal(t, "ClusterImageScanner", commits[0].Author.Name)
	assert.Equal(t, string(content), fileContent(t, commits[0], outputFileName))
	assert.Equal(t, "seed", fileContent(t, commits[0], "README.md"))
	assert.Equal(t, "initial commit", commits[1].Message)
}

func TestGit_Write_PushesOneCommitPerChange(t *testing.T) {
	remoteDir := newRemote(t)
	writer := newWriterInWorkingDirectory(t, remoteDir)

	_, err := writer.Write([]byte(`{"run":1}`))
	require.NoError(t, err)
	written, err := writer.Write([]byte(`{"run":2}`))

	require.NoError(t, err)
	assert.Equal(t, len(`{"run":2}`), written)
	commits := remoteCommits(t, remoteDir)
	require.Len(t, commits, 3)
	assert.JSONEq(t, `{"run":2}`, fileContent(t, commits[0], outputFileName))
	assert.JSONEq(t, `{"run":1}`, fileContent(t, commits[1], outputFileName))
}

func TestGit_Write_ReturnsErrorWhenContentIsUnchanged(t *testing.T) {
	remoteDir := newRemote(t)
	writer := newWriterInWorkingDirectory(t, remoteDir)
	content := []byte(`{"images":["example"]}`)
	_, err := writer.Write(content)
	require.NoError(t, err)

	written, err := writer.Write(content)

	require.ErrorIs(t, err, goGit.ErrEmptyCommit)
	assert.Zero(t, written)
	assert.Len(t, remoteCommits(t, remoteDir), 2)
}

func TestGit_Write_ReturnsErrorWhenPushFails(t *testing.T) {
	remoteDir := newRemote(t)
	writer := newWriterInWorkingDirectory(t, remoteDir)
	require.NoError(t, os.RemoveAll(remoteDir))

	written, err := writer.Write([]byte(`{"images":["example"]}`))

	require.Error(t, err)
	assert.Zero(t, written)
}

func TestGetGithubToken_ReturnsErrorWhenPrivateKeyFileIsMissing(t *testing.T) {
	token, err := GetGithubToken(filepath.Join(t.TempDir(), "missing"), 12345, 67890)

	require.ErrorIs(t, err, os.ErrNotExist)
	assert.Empty(t, token)
}

func TestGetGithubToken_ReturnsErrorWhenPrivateKeyIsInvalid(t *testing.T) {
	token, err := GetGithubToken(writeInvalidPrivateKey(t), 12345, 67890)

	require.Error(t, err)
	assert.Empty(t, token)
}

func TestGetGithubToken_RequestsInstallationTokenWithSignedJwt(t *testing.T) {
	keyFile, key := writePrivateKey(t)
	var request *http.Request
	stubDefaultTransport(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		request = r
		return jsonResponse(http.StatusCreated, `{"token":"installation-token","expires_at":"2030-01-01T00:00:00Z"}`), nil
	}))

	token, err := GetGithubToken(keyFile, 12345, 67890)

	require.NoError(t, err)
	assert.Equal(t, "installation-token", token)
	require.NotNil(t, request)
	assert.Equal(t, http.MethodPost, request.Method)
	assert.Equal(t, "https://api.github.com/app/installations/67890/access_tokens", request.URL.String())
	assert.Equal(t, "application/vnd.github.machine-man-preview+json", request.Header.Get("Accept"))

	signedJwt, found := strings.CutPrefix(request.Header.Get("Authorization"), "Bearer ")
	require.True(t, found, "Authorization header must hold a bearer token")
	claims := &jwt.RegisteredClaims{}
	_, err = jwt.ParseWithClaims(signedJwt, claims, func(*jwt.Token) (any, error) {
		return &key.PublicKey, nil
	}, jwt.WithValidMethods([]string{"RS256"}))
	require.NoError(t, err)
	assert.Equal(t, "12345", claims.Issuer)
	require.NotNil(t, claims.ExpiresAt)
	assert.WithinDuration(t, time.Now().Add(9*time.Minute), claims.ExpiresAt.Time, time.Minute)
}

func TestGetGithubToken_ReturnsErrorWhenResponseIsNotJson(t *testing.T) {
	keyFile, _ := writePrivateKey(t)
	stubDefaultTransport(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
		return jsonResponse(http.StatusBadGateway, "bad gateway"), nil
	}))

	token, err := GetGithubToken(keyFile, 12345, 67890)

	require.Error(t, err)
	assert.Empty(t, token)
}
