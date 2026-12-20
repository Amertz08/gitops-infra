package tags

import "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

// Name returns the per-resource Name tag. Environment/ManagedBy come from aws:defaultTags.
func Name(name string) pulumi.StringMap {
	return pulumi.StringMap{"Name": pulumi.String(name)}
}
