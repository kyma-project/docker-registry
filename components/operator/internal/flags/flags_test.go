package flags

import (
	"testing"

	"github.com/kyma-project/docker-registry/components/operator/api/v1alpha1"
	"github.com/kyma-project/manager-toolkit/installation/chart"
	"github.com/stretchr/testify/require"
)

func Test_flagsBuilder_strvalsInjection(t *testing.T) {
	t.Run("comma in host value does not inject extra assignments", func(t *testing.T) {
		// A naive key=value build would let the comma start a second
		// assignment (virtualService.enabled=true was already set, but an
		// attacker could flip arbitrary values, e.g. image or privileged).
		payload := "evil.example.com,image=attacker/malicious,securityContext.privileged=true"

		flags, err := NewBuilder().
			WithVirtualService(payload, "kyma-system/kyma-gateway").
			Build()
		require.NoError(t, err)

		vs, ok := flags["virtualService"].(map[string]interface{})
		require.True(t, ok)
		// the whole payload is kept as a single literal host value
		require.Equal(t, payload, vs["host"])
		require.Equal(t, "kyma-system/kyma-gateway", vs["gateway"])
		// no injected keys leaked anywhere
		require.NotContains(t, flags, "image")
		require.NotContains(t, flags, "securityContext")
		require.NotContains(t, vs, "image")
	})

	t.Run("strvals metacharacters round-trip as a literal scalar", func(t *testing.T) {
		for _, payload := range []string{
			`a,b`,
			`a=b`,
			`a.b`,
			`a[0]`,
			`{a}`,
			`back\slash`,
			`host,virtualService.enabled=false`,
		} {
			flags, err := NewBuilder().
				WithS3(&v1alpha1.StorageS3{Bucket: payload, Region: "eu"}, nil).
				Build()
			require.NoError(t, err)

			s3, ok := flags["s3"].(map[string]interface{})
			require.True(t, ok, "payload %q", payload)
			require.Equal(t, payload, s3["bucket"], "payload %q must survive as a literal", payload)
			require.Equal(t, "eu", s3["region"])
			// the only top-level keys are the storage discriminator and s3 block
			require.ElementsMatch(t, []string{"storage", "s3"}, keysOf(flags), "payload %q", payload)
		}
	})

	t.Run("injection via storage secret value is neutralized", func(t *testing.T) {
		flags, err := NewBuilder().
			WithS3(
				&v1alpha1.StorageS3{Bucket: "bucket", Region: "eu"},
				&v1alpha1.StorageS3Secrets{
					AccessKey: "key,secrets.s3.secretKey=leaked",
					SecretKey: "secret",
				},
			).
			Build()
		require.NoError(t, err)

		secrets, ok := flags["secrets"].(map[string]interface{})
		require.True(t, ok)
		s3Secrets, ok := secrets["s3"].(map[string]interface{})
		require.True(t, ok)
		require.Equal(t, "key,secrets.s3.secretKey=leaked", s3Secrets["accessKey"])
		require.Equal(t, "secret", s3Secrets["secretKey"])
	})
}

func keysOf(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

func Test_flagsBuilder_Build(t *testing.T) {
	t.Run("build empty flags", func(t *testing.T) {
		flags, err := NewBuilder().Build()
		require.NoError(t, err)
		require.Equal(t, map[string]interface{}{}, flags)
	})

	t.Run("build flags", func(t *testing.T) {
		expectedFlags := map[string]interface{}{
			"registryHTTPSecret": "testHttpSecret",
			"dockerRegistry": map[string]interface{}{
				"password": "testPassword",
				"username": "testUsername",
			},
			"registryNodePort": int64(1234),
			"commonLabels": map[string]interface{}{
				"app.kubernetes.io/managed-by": "test",
			},
		}

		flags, err := NewBuilder().
			WithNodePort(1234).
			WithRegistryCredentials("testUsername", "testPassword").
			WithRegistryHttpSecret("testHttpSecret").
			WithManagedByLabel("test").
			Build()

		require.NoError(t, err)
		require.Equal(t, expectedFlags, flags)
	})

	t.Run("build registry flags only", func(t *testing.T) {
		expectedFlags := map[string]interface{}{
			"dockerRegistry": map[string]interface{}{
				"password": "testPassword",
				"username": "testUsername",
			},
		}

		flags, err := NewBuilder().
			WithRegistryCredentials("testUsername", "testPassword").
			Build()

		require.NoError(t, err)
		require.Equal(t, expectedFlags, flags)
	})
}

func Test_flagsBuilder_withRollme(t *testing.T) {
	t.Run("add rollme flag", func(t *testing.T) {
		builder := Builder{
			FlagsBuilder: chart.NewFlagsBuilder(),
		}

		_ = builder.withRollme("reason=test")

		expectedFlags := map[string]interface{}{
			"rollme": "reason=test",
		}

		flags, err := builder.Build()
		require.NoError(t, err)
		require.Equal(t, expectedFlags, flags)
	})

	t.Run("add value to existing rollme flag", func(t *testing.T) {
		builder := Builder{
			FlagsBuilder: chart.NewFlagsBuilder(),
		}

		_ = builder.
			withRollme("reason=test").
			withRollme("another-reason=test-2").
			withRollme("test=test2")

		expectedFlags := map[string]interface{}{
			"rollme": "reason=test,another-reason=test-2,test=test2",
		}

		flags, err := builder.Build()
		require.NoError(t, err)
		require.Equal(t, expectedFlags, flags)
	})
}

func Test_flagsBuilder_WithLogging(t *testing.T) {
	t.Run("set log level and format with access logs enabled", func(t *testing.T) {
		expectedFlags := map[string]interface{}{
			"configData": map[string]interface{}{
				"log": map[string]interface{}{
					"level":     "debug",
					"formatter": "json",
					"accesslog": map[string]interface{}{
						"disabled": false,
					},
				},
			},
			"rollme": "configData.log.level=debug,configData.log.formatter=json,configData.log.accesslog.disabled=false",
		}

		flags, err := NewBuilder().
			WithLogging("debug", "json", true).
			Build()

		require.NoError(t, err)
		require.Equal(t, expectedFlags, flags)
	})

	t.Run("set log level and format with access logs disabled", func(t *testing.T) {
		expectedFlags := map[string]interface{}{
			"configData": map[string]interface{}{
				"log": map[string]interface{}{
					"level":     "info",
					"formatter": "text",
					"accesslog": map[string]interface{}{
						"disabled": true,
					},
				},
			},
			"rollme": "configData.log.level=info,configData.log.formatter=text,configData.log.accesslog.disabled=true",
		}

		flags, err := NewBuilder().
			WithLogging("info", "text", false).
			Build()

		require.NoError(t, err)
		require.Equal(t, expectedFlags, flags)
	})

	t.Run("skip level and format when empty", func(t *testing.T) {
		expectedFlags := map[string]interface{}{
			"configData": map[string]interface{}{
				"log": map[string]interface{}{
					"accesslog": map[string]interface{}{
						"disabled": true,
					},
				},
			},
			"rollme": "configData.log.accesslog.disabled=true",
		}

		flags, err := NewBuilder().
			WithLogging("", "", false).
			Build()

		require.NoError(t, err)
		require.Equal(t, expectedFlags, flags)
	})
}

func Test_flagsBuilder_credentialsRollme(t *testing.T) {
	rollmeOf := func(t *testing.T, build func(*Builder) *Builder) string {
		t.Helper()
		flags, err := build(NewBuilder()).Build()
		require.NoError(t, err)
		rollme, found := flags["rollme"]
		require.True(t, found, "expected storage credentials to produce a rollme value")
		return rollme.(string)
	}

	t.Run("rotated credentials change the rollme value", func(t *testing.T) {
		testCases := map[string]struct {
			before func(*Builder) *Builder
			after  func(*Builder) *Builder
		}{
			"azure": {
				before: func(b *Builder) *Builder {
					return b.WithAzure(&v1alpha1.StorageAzureSecrets{AccountName: "name", AccountKey: "old-key", Container: "container"})
				},
				after: func(b *Builder) *Builder {
					return b.WithAzure(&v1alpha1.StorageAzureSecrets{AccountName: "name", AccountKey: "new-key", Container: "container"})
				},
			},
			"s3": {
				before: func(b *Builder) *Builder {
					return b.WithS3(&v1alpha1.StorageS3{Bucket: "bucket", Region: "region"}, &v1alpha1.StorageS3Secrets{AccessKey: "access", SecretKey: "old-key"})
				},
				after: func(b *Builder) *Builder {
					return b.WithS3(&v1alpha1.StorageS3{Bucket: "bucket", Region: "region"}, &v1alpha1.StorageS3Secrets{AccessKey: "access", SecretKey: "new-key"})
				},
			},
			"gcs": {
				before: func(b *Builder) *Builder {
					return b.WithGCS(&v1alpha1.StorageGCS{Bucket: "bucket"}, &v1alpha1.StorageGCSSecrets{AccountKey: "old-key"})
				},
				after: func(b *Builder) *Builder {
					return b.WithGCS(&v1alpha1.StorageGCS{Bucket: "bucket"}, &v1alpha1.StorageGCSSecrets{AccountKey: "new-key"})
				},
			},
		}

		for name, testCase := range testCases {
			t.Run(name, func(t *testing.T) {
				before := rollmeOf(t, testCase.before)
				after := rollmeOf(t, testCase.after)

				require.NotEqual(t, before, after)
				// the same credentials have to produce the same value, otherwise the registry
				// would be restarted on every reconciliation
				require.Equal(t, before, rollmeOf(t, testCase.before))
			})
		}
	})

	t.Run("rollme does not leak credentials", func(t *testing.T) {
		secret := "super-secret-value"

		rollmes := []string{
			rollmeOf(t, func(b *Builder) *Builder {
				return b.WithAzure(&v1alpha1.StorageAzureSecrets{AccountName: "name", AccountKey: secret, Container: "container"})
			}),
			rollmeOf(t, func(b *Builder) *Builder {
				return b.WithS3(&v1alpha1.StorageS3{Bucket: "bucket", Region: "region"}, &v1alpha1.StorageS3Secrets{AccessKey: "access", SecretKey: secret})
			}),
			rollmeOf(t, func(b *Builder) *Builder {
				return b.WithGCS(&v1alpha1.StorageGCS{Bucket: "bucket"}, &v1alpha1.StorageGCSSecrets{AccountKey: secret})
			}),
		}

		for _, rollme := range rollmes {
			require.NotContains(t, rollme, secret)
		}
	})

	t.Run("storage without credentials does not set rollme", func(t *testing.T) {
		flags, err := NewBuilder().
			WithS3(&v1alpha1.StorageS3{Bucket: "bucket", Region: "region"}, nil).
			Build()

		require.NoError(t, err)
		require.NotContains(t, flags, "rollme")
	})
}
