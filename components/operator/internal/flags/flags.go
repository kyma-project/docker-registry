package flags

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/kyma-project/docker-registry/components/operator/api/v1alpha1"
	"github.com/kyma-project/manager-toolkit/installation/chart"
	corev1 "k8s.io/api/core/v1"
)

const (
	FullnameOverride = "dockerregistry"
)

type Builder struct {
	chart.FlagsBuilder
	rollmeValues []string
}

func NewBuilder() *Builder {
	return &Builder{
		FlagsBuilder: chart.NewFlagsBuilder(),
	}
}

// strvalsEscaper backslash-escapes every character that Helm's strvals parser
// treats as syntax. chart.FlagsBuilder.Build formats each flag as "key=value"
// and feeds it to strvals.ParseInto, so an unescaped value containing these
// characters would be parsed as additional value assignments (values injection).
// The backslash itself must be escaped first so pre-existing backslashes are not
// consumed as escapes. Escaping a non-syntactic rune is a no-op for strvals,
// so this is safe to apply to any value.
var strvalsEscaper = strings.NewReplacer(
	`\`, `\\`,
	`,`, `\,`,
	`=`, `\=`,
	`.`, `\.`,
	`[`, `\[`,
	`]`, `\]`,
	`{`, `\{`,
	`}`, `\}`,
)

// withString sets a flag whose VALUE is an untrusted string (sourced from the
// DockerRegistry CR spec or a referenced Secret), escaping it so it is always
// parsed as a single literal scalar and cannot inject extra value assignments.
// Keys are operator-controlled constants and are passed through unchanged.
func (fb *Builder) withString(key, value string) {
	_ = fb.With(key, strvalsEscaper.Replace(value))
}

func (fb *Builder) WithFullname(fullname string) *Builder {
	_ = fb.With("FullnameOverride", fullname)
	return fb
}

func (fb *Builder) WithRegistryCredentials(username, password string) *Builder {
	fb.withString("dockerRegistry.username", username)
	fb.withString("dockerRegistry.password", password)
	return fb
}

func (fb *Builder) WithRegistryHttpSecret(httpSecret string) *Builder {
	fb.withString("registryHTTPSecret", httpSecret)
	return fb
}

func (fb *Builder) WithServicePort(servicePort int64) *Builder {
	_ = fb.With("service.port", servicePort)
	_ = fb.With("configData.http.addr", fmt.Sprintf(":%d", servicePort))
	return fb
}

func (fb *Builder) WithVirtualService(host, gateway string) *Builder {
	_ = fb.With("virtualService.enabled", true)
	fb.withString("virtualService.host", host)
	fb.withString("virtualService.gateway", gateway)
	return fb
}

func (fb *Builder) WithNodePort(nodePort int64) *Builder {
	_ = fb.With("registryNodePort", nodePort)
	return fb
}

func (fb *Builder) WithPVCDisabled() *Builder {
	_ = fb.With("persistence.enabled", false)
	return fb
}

func (fb *Builder) WithAzure(secret *v1alpha1.StorageAzureSecrets) *Builder {
	_ = fb.With("storage", "azure")
	fb.withString("secrets.azure.accountName", secret.AccountName)
	fb.withString("secrets.azure.accountKey", secret.AccountKey)
	fb.withString("secrets.azure.container", secret.Container)
	// restart the registry deployment to pick up rotated credentials
	return fb.withCredentialsRollme("secrets.azure", secret.AccountName, secret.AccountKey, secret.Container)
}

func (fb *Builder) WithS3(config *v1alpha1.StorageS3, secret *v1alpha1.StorageS3Secrets) *Builder {
	_ = fb.With("storage", "s3")
	fb.withString("s3.bucket", config.Bucket)
	fb.withString("s3.region", config.Region)
	_ = fb.With("s3.encrypt", config.Encrypt)
	_ = fb.With("s3.secure", config.Secure)

	if config.RegionEndpoint != "" {
		fb.withString("s3.regionEndpoint", config.RegionEndpoint)
	}

	if secret != nil {
		fb.withString("secrets.s3.accessKey", secret.AccessKey)
		fb.withString("secrets.s3.secretKey", secret.SecretKey)
		// restart the registry deployment to pick up rotated credentials
		fb = fb.withCredentialsRollme("secrets.s3", secret.AccessKey, secret.SecretKey)
	}

	return fb
}

func (fb *Builder) WithDeleteEnabled(enabled bool) *Builder {
	_ = fb.With("configData.storage.delete.enabled", enabled)
	// restart deployment registry deploy to fetch new configuration from configmap
	// set rollme value to the constant value (reason) to not restart deployment on every reconciliation
	return fb.withRollme(fmt.Sprintf("configData.storage.delete.enabled=%t", enabled))
}

func (fb *Builder) WithFilesystem() *Builder {
	_ = fb.With("storage", "filesystem")
	_ = fb.With("configData.storage.filesystem.rootdirectory", "/var/lib/registry")
	return fb
}

func (fb *Builder) WithPVC(config *v1alpha1.StoragePVC) *Builder {
	_ = fb.With("persistence.enabled", true)
	fb.withString("persistence.existingClaim", config.Name)
	return fb
}

func (fb *Builder) WithGCS(config *v1alpha1.StorageGCS, secret *v1alpha1.StorageGCSSecrets) *Builder {
	_ = fb.With("storage", "gcs")
	fb.withString("gcs.bucket", config.Bucket)

	if config.Rootdirectory != "" {
		fb.withString("gcs.rootdirectory", config.Rootdirectory)
	}

	if config.Chunksize != 0 {
		_ = fb.With("gcs.chunkSize", config.Chunksize)
	}

	if secret != nil {
		fb.withString("secrets.gcs.accountkey", secret.AccountKey)
		// restart the registry deployment to pick up rotated credentials
		fb = fb.withCredentialsRollme("secrets.gcs", secret.AccountKey)
	}

	return fb
}

func (fb *Builder) WithManagedByLabel(managedBy string) *Builder {
	_ = fb.With("commonLabels.app\\.kubernetes\\.io/managed-by", managedBy)
	return fb
}

func (fb *Builder) WithLogging(level, format string, accessLogEnabled bool) *Builder {
	if level != "" {
		_ = fb.With("configData.log.level", level)
		// restart deployment registry to fetch new logging configuration
		fb = fb.withRollme(fmt.Sprintf("configData.log.level=%s", level))
	}
	if format != "" {
		_ = fb.With("configData.log.formatter", format)
		// restart deployment registry to fetch new logging configuration
		fb = fb.withRollme(fmt.Sprintf("configData.log.formatter=%s", format))
	}
	// Access logs use Apache Combined Log Format and cannot use json/text formatter
	_ = fb.With("configData.log.accesslog.disabled", !accessLogEnabled)
	fb = fb.withRollme(fmt.Sprintf("configData.log.accesslog.disabled=%t", !accessLogEnabled))
	return fb
}

// WithResources sets the compute resource requirements for the docker-registry container.
// When not called, the chart defaults apply (limits: 400m CPU / 800Mi memory).
func (fb *Builder) WithResources(res corev1.ResourceRequirements) *Builder {
	for name, qty := range res.Limits {
		_ = fb.With(fmt.Sprintf("resources.limits.%s", name), qty.String())
	}
	for name, qty := range res.Requests {
		_ = fb.With(fmt.Sprintf("resources.requests.%s", name), qty.String())
	}
	return fb
}

// WithReplicas sets the number of docker-registry pod replicas.
// When not called, the chart default of 1 replica applies.
func (fb *Builder) WithReplicas(replicas int32) *Builder {
	_ = fb.With("replicaCount", replicas)
	return fb
}

// withCredentialsRollme adds a rollme entry derived from storage credentials so that rotating them
// restarts the registry deployment. Only a digest is used, because the rollme value ends up in a
// pod annotation that is readable by anyone who can read pods.
func (fb *Builder) withCredentialsRollme(name string, credentials ...string) *Builder {
	digest := sha256.Sum256([]byte(strings.Join(credentials, "\x00")))
	return fb.withRollme(fmt.Sprintf("%s=%s", name, hex.EncodeToString(digest[:])[:16]))
}

// withRollme allows to set custom values for the `rollme` field in chart
// it merges values for many command executions in format <value1>,<value2>,...,<valueN>
func (fb *Builder) withRollme(value string) *Builder {
	fb.rollmeValues = append(fb.rollmeValues, value)
	_ = fb.With("rollme", strings.Join(fb.rollmeValues, "\\,"))
	return fb
}
