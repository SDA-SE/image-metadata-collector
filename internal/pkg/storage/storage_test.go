package storage

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SDA-SE/image-metadata-collector/internal/pkg/storage/api"
	"github.com/SDA-SE/image-metadata-collector/internal/pkg/storage/s3"
)

func closeWriter(t *testing.T, writer io.Writer) {
	t.Helper()

	closer, ok := writer.(io.Closer)
	require.True(t, ok, "writer must be closable")
	require.NoError(t, closer.Close())
}

func TestNewStorage_WritesToStdout(t *testing.T) {
	writer, err := NewStorage(&StorageConfig{StorageFlag: "stdout"}, "test")

	require.NoError(t, err)
	assert.Same(t, os.Stdout, writer)
}

func TestNewStorage_WritesToNamedFile(t *testing.T) {
	fileName := filepath.Join(t.TempDir(), "report.json")

	writer, err := NewStorage(&StorageConfig{StorageFlag: "fs", FileName: fileName}, "test")

	require.NoError(t, err)
	_, err = writer.Write([]byte(`{"images":[]}`))
	require.NoError(t, err)
	closeWriter(t, writer)
	content, err := os.ReadFile(fileName)
	require.NoError(t, err)
	assert.JSONEq(t, `{"images":[]}`, string(content))
}

func TestNewStorage_NamesFileAfterEnvironmentByDefault(t *testing.T) {
	t.Chdir(t.TempDir())

	writer, err := NewStorage(&StorageConfig{StorageFlag: "fs"}, "test")

	require.NoError(t, err)
	closeWriter(t, writer)
	assert.FileExists(t, "test-output.json")
}

func TestNewStorage_CreatesS3Storage(t *testing.T) {
	cfg := &StorageConfig{
		StorageFlag: "s3",
		S3Config:    s3.S3Config{S3BucketName: "test-bucket", S3Region: "eu-central-1"},
	}

	writer, err := NewStorage(cfg, "test")

	require.NoError(t, err)
	assert.NotNil(t, writer)
}

func TestNewStorage_CreatesApiStorage(t *testing.T) {
	cfg := &StorageConfig{
		StorageFlag: "api",
		ApiConfig: api.ApiConfig{
			ApiKey:       "key",
			ApiSignature: "signature",
			ApiEndpoint:  "https://api.example.com/images",
		},
	}

	writer, err := NewStorage(cfg, "test")

	require.NoError(t, err)
	assert.NotNil(t, writer)
}

func TestNewStorage_ReturnsErrorOfSelectedStorage(t *testing.T) {
	tests := []struct {
		storageFlag string
		wantErr     string
	}{
		{storageFlag: "s3", wantErr: "S3_BUCKET is not set"},
		{storageFlag: "api", wantErr: "missing Api Key"},
		{storageFlag: "git", wantErr: "missing git Url"},
		{storageFlag: "unknown", wantErr: "storage flag unknown is not supported"},
		{storageFlag: "", wantErr: "storage flag  is not supported"},
	}

	for _, tt := range tests {
		t.Run(tt.storageFlag, func(t *testing.T) {
			_, err := NewStorage(&StorageConfig{StorageFlag: tt.storageFlag}, "test")

			require.EqualError(t, err, tt.wantErr)
		})
	}
}
