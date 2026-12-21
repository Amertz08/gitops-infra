package main

import (
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/ops-cluster-iam/pkg/roles"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/config"
)

func main() {
	pulumi.Run(program)
}

func program(ctx *pulumi.Context) error {
	if ctx.Stack() != "ops" {
		return fmt.Errorf("unknown stack: %s", ctx.Stack())
	}
	ref, err := pulumi.NewStackReference(ctx, "dns-stack", &pulumi.StackReferenceArgs{
		Name: pulumi.String(config.New(ctx, "ops-cluster-iam").Require("dnsStackRef")),
	})
	if err != nil {
		return err
	}
	out, err := roles.New(ctx, roles.Args{
		Name:   "ops",
		Region: config.New(ctx, "aws").Require("region"),
		ExternalDnsZoneIds: pulumi.StringArray{
			stringOutput(ref, "internalZoneId"),
			stringOutput(ref, "publicZoneId"),
		},
	})
	if err != nil {
		return err
	}
	ctx.Export("clusterRoleArn", out.ClusterRoleArn)
	ctx.Export("nodeRoleArn", out.NodeRoleArn)
	ctx.Export("argocdCapabilityRoleArn", out.ArgoCdRoleArn)
	ctx.Export("externalSecretsRoleArn", out.ExternalSecretsRoleArn)
	ctx.Export("karpenterControllerRoleArn", out.KarpenterControllerRoleArn)
	ctx.Export("karpenterNodeRoleArn", out.KarpenterNodeRoleArn)
	ctx.Export("ebsCsiDriverRoleArn", out.EbsCsiDriverRoleArn)
	ctx.Export("externalDnsRoleArn", out.ExternalDnsRoleArn)
	return nil
}

func stringOutput(ref *pulumi.StackReference, key string) pulumi.StringOutput {
	return ref.GetOutput(pulumi.String(key)).ApplyT(func(v any) (string, error) {
		return toString(key, v)
	}).(pulumi.StringOutput)
}

// toString converts a stack-reference string output; a missing output (nil) is an error.
func toString(key string, v any) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("stack output %s: want a string, got %T", key, v)
	}
	return s, nil
}
