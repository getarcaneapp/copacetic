package patch

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/distribution/reference"
	"github.com/go-openapi/testify/v2/assert"
	"github.com/go-openapi/testify/v2/require"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	v1types "github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"getarcane.dev/copacetic/internal/types"
)

const stalePlatformTimestamp = "2020-01-01T00:00:00Z"

// pushPlatformImage pushes a random image with the given media type to
// repo:tag and returns its descriptor, as copa records it after patching.
func pushPlatformImage(t *testing.T, repo, tag string, mt v1types.MediaType, arch string, withPlatform bool) (reference.Named, ocispec.Descriptor) {
	t.Helper()

	img, err := random.Image(256, 1)
	require.NoError(t, err)
	img, err = mutate.ConfigFile(mutate.MediaType(img, mt), &v1.ConfigFile{OS: "linux", Architecture: arch})
	require.NoError(t, err)

	ref, err := name.ParseReference(repo + ":" + tag)
	require.NoError(t, err)
	require.NoError(t, remote.Write(ref, img))

	hash, err := img.Digest()
	require.NoError(t, err)
	size, err := img.Size()
	require.NoError(t, err)
	named, err := reference.ParseNamed(repo + ":" + tag)
	require.NoError(t, err)

	if !withPlatform {
		return named, ocispec.Descriptor{
			Digest:      digest.Digest(hash.String()),
			Size:        size,
			Annotations: map[string]string{annotationCreated: stalePlatformTimestamp},
		}
	}
	return named, ocispec.Descriptor{
		MediaType:   string(mt),
		Digest:      digest.Digest(hash.String()),
		Size:        size,
		Platform:    &ocispec.Platform{OS: "linux", Architecture: arch},
		Annotations: map[string]string{annotationCreated: stalePlatformTimestamp},
	}
}

func fetchIndex(t *testing.T, ref string) (v1types.MediaType, *v1.IndexManifest) {
	t.Helper()

	parsed, err := name.ParseReference(ref)
	require.NoError(t, err)
	desc, err := remote.Get(parsed)
	require.NoError(t, err)
	idx, err := desc.ImageIndex()
	require.NoError(t, err)
	manifest, err := idx.IndexManifest()
	require.NoError(t, err)
	return desc.MediaType, manifest
}

func TestCreateMultiPlatformManifest(t *testing.T) {
	tests := []struct {
		name         string
		mediaType    v1types.MediaType
		withPlatform bool
		wantIndex    v1types.MediaType
		wantAnnotate bool
	}{
		{
			name:         "OCI manifests produce an annotated OCI index",
			mediaType:    v1types.OCIManifestSchema1,
			withPlatform: true,
			wantIndex:    v1types.OCIImageIndex,
			wantAnnotate: true,
		},
		{
			name:         "Docker manifests produce a Docker manifest list without annotations",
			mediaType:    v1types.DockerManifestSchema2,
			withPlatform: true,
			wantIndex:    v1types.DockerManifestList,
		},
		{
			name:         "missing media type and platform are read from the registry",
			mediaType:    v1types.OCIManifestSchema1,
			wantIndex:    v1types.OCIImageIndex,
			wantAnnotate: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(registry.New())
			t.Cleanup(server.Close)
			repo := strings.TrimPrefix(server.URL, "http://") + "/library/app"

			// The original multi-platform image, whose index annotations carry over.
			original, ok := mutate.Annotations(empty.Index, map[string]string{
				annotationVersion:  "1.0.0",
				"org.example.kept": "yes",
			}).(v1.ImageIndex)
			require.True(t, ok)
			originalRef, err := name.ParseReference(repo + ":1.0.0")
			require.NoError(t, err)
			require.NoError(t, remote.WriteIndex(originalRef, original))
			originalNamed, err := reference.ParseNamed(repo + ":1.0.0")
			require.NoError(t, err)

			patchedAMD64, amd64Desc := pushPlatformImage(t, repo, "1.0.0-patched-amd64", tt.mediaType, "amd64", tt.withPlatform)
			preservedARM64, arm64Desc := pushPlatformImage(t, repo, "1.0.0-arm64", tt.mediaType, "arm64", tt.withPlatform)

			target, err := reference.ParseNamed(repo + ":1.0.0-patched")
			require.NoError(t, err)
			targetTagged, ok := target.(reference.NamedTagged)
			require.True(t, ok)

			err = createMultiPlatformManifest(context.Background(), targetTagged, []types.PatchResult{
				{OriginalRef: originalNamed, PatchedRef: patchedAMD64, PatchedDesc: &amd64Desc},
				{OriginalRef: preservedARM64, PatchedRef: preservedARM64, PatchedDesc: &arm64Desc},
				// A duplicate digest must collapse into one index entry.
				{OriginalRef: preservedARM64, PatchedRef: preservedARM64, PatchedDesc: &arm64Desc},
			}, map[string]string{
				annotationVersion:  "1.0.0",
				"org.example.kept": "yes",
			}, nil)
			require.NoError(t, err)

			mt, index := fetchIndex(t, repo+":1.0.0-patched")
			assert.Equal(t, tt.wantIndex, mt)
			require.Len(t, index.Manifests, 2)

			byArch := map[string]v1.Descriptor{}
			for _, m := range index.Manifests {
				require.NotNil(t, m.Platform)
				assert.Equal(t, tt.mediaType, m.MediaType)
				byArch[m.Platform.Architecture] = m
			}
			assert.Equal(t, amd64Desc.Digest.String(), byArch["amd64"].Digest.String())
			assert.Equal(t, arm64Desc.Digest.String(), byArch["arm64"].Digest.String())

			// Preserved platforms always keep their original timestamp.
			assert.Equal(t, stalePlatformTimestamp, byArch["arm64"].Annotations[annotationCreated])

			if !tt.wantAnnotate {
				assert.Empty(t, index.Annotations)
				assert.Equal(t, stalePlatformTimestamp, byArch["amd64"].Annotations[annotationCreated])
				return
			}
			assert.Equal(t, "1.0.0-patched", index.Annotations[annotationVersion])
			assert.Equal(t, "yes", index.Annotations["org.example.kept"])
			assert.NotEmpty(t, index.Annotations[copaAnnotationKeyPrefix+".patched"])
			assert.NotEmpty(t, index.Annotations[annotationCreated])
			assert.NotEqual(t, stalePlatformTimestamp, byArch["amd64"].Annotations[annotationCreated])
		})
	}
}

func TestCopyPreservedSources(t *testing.T) {
	srcServer := httptest.NewServer(registry.New())
	t.Cleanup(srcServer.Close)
	dstServer := httptest.NewServer(registry.New())
	t.Cleanup(dstServer.Close)
	srcRepo := strings.TrimPrefix(srcServer.URL, "http://") + "/lib/app"
	dstRepo := strings.TrimPrefix(dstServer.URL, "http://") + "/team/app"

	srcNamed, desc := pushPlatformImage(t, srcRepo, "1", v1types.OCIManifestSchema1, "arm64", true)
	target, err := name.NewRepository(dstRepo)
	require.NoError(t, err)
	dstDigest := target.Digest(desc.Digest.String())

	t.Run("copies sources from another repository", func(t *testing.T) {
		_, err := remote.Head(dstDigest)
		require.Error(t, err, "child must be absent before the copy")

		require.NoError(t, copyPreservedSources(context.Background(), []types.PatchResult{{PatchedRef: srcNamed, PatchedDesc: &desc}}, target))

		_, err = remote.Head(dstDigest)
		assert.NoError(t, err, "child must exist in the target repository after the copy")
	})

	t.Run("skips sources already in the target repository", func(t *testing.T) {
		// This reference does not exist; copying it would fail.
		missing, err := reference.ParseNamed(dstRepo + ":patched-arm64")
		require.NoError(t, err)
		other := ocispec.Descriptor{Digest: digest.FromString("missing")}
		assert.NoError(t, copyPreservedSources(context.Background(), []types.PatchResult{{PatchedRef: missing, PatchedDesc: &other}}, target))
	})

	t.Run("reports copy failures", func(t *testing.T) {
		missing, err := reference.ParseNamed(srcRepo + ":does-not-exist")
		require.NoError(t, err)
		other := ocispec.Descriptor{Digest: digest.FromString("missing")}
		assert.Error(t, copyPreservedSources(context.Background(), []types.PatchResult{{PatchedRef: missing, PatchedDesc: &other}}, target))
	})
}

func TestMultiPlatformIndexAnnotationsLineagePrecedence(t *testing.T) {
	imageName, err := reference.ParseNormalizedNamed("registry.example.com/team/app:1.0-patched")
	require.NoError(t, err)
	tagged, ok := imageName.(reference.NamedTagged)
	require.True(t, ok)

	original := map[string]string{
		ocispec.AnnotationVersion:         "1.0",
		types.AnnotationPatchOriginKind:   types.PatchOriginImage,
		types.AnnotationPatchOriginName:   "registry.example.com/stale:latest",
		types.AnnotationPatchOriginDigest: digest.FromString("stale").String(),
		"com.example.preserved":           "value",
	}
	lineage := &types.SourceLineage{
		Kind:   types.PatchOriginImage,
		Name:   "registry.example.com/team/app:1.0",
		Digest: digest.FromString("source-index"),
	}
	created := time.Date(2026, time.August, 26, 8, 30, 0, 0, time.UTC)

	annotations := multiPlatformIndexAnnotations(tagged, original, lineage, created)

	assert.Equal(t, lineage.Name, annotations[types.AnnotationPatchOriginName])
	assert.Equal(t, lineage.Digest.String(), annotations[types.AnnotationPatchOriginDigest])
	assert.Equal(t, created.Format(time.RFC3339), annotations[ocispec.AnnotationCreated])
	assert.Equal(t, created.Format(time.RFC3339), annotations[copaAnnotationKeyPrefix+".patched"])
	assert.Equal(t, "1.0-patched", annotations[ocispec.AnnotationVersion])
	assert.Equal(t, "value", annotations["com.example.preserved"])
	assert.Equal(t, "registry.example.com/stale:latest", original[types.AnnotationPatchOriginName], "source annotations must not be mutated")
}

func TestMultiPlatformIndexAnnotationsOmitUnknownLineage(t *testing.T) {
	imageName, err := reference.ParseNormalizedNamed("registry.example.com/team/app:patched")
	require.NoError(t, err)
	tagged, ok := imageName.(reference.NamedTagged)
	require.True(t, ok)

	annotations := multiPlatformIndexAnnotations(tagged, map[string]string{
		types.AnnotationPatchOriginKind:   types.PatchOriginImage,
		types.AnnotationPatchOriginName:   "registry.example.com/stale:latest",
		types.AnnotationPatchOriginDigest: digest.FromString("stale").String(),
	}, nil, time.Unix(0, 0))

	assert.NotContains(t, annotations, types.AnnotationPatchOriginName)
	assert.NotContains(t, annotations, types.AnnotationPatchOriginDigest)
}
