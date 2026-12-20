package main

import (
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/ops-cluster-iam/pkg/grafanadb"
	"github.com/adammertz/gitops-infra/pulumi/ops-cluster-iam/pkg/loki"
	"github.com/adammertz/gitops-infra/pulumi/ops-cluster-iam/pkg/roles"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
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
	out, err := roles.New(ctx, roles.Args{Name: "ops", Region: config.New(ctx, "aws").Require("region")})
	if err != nil {
		return err
	}
	id, err := aws.GetCallerIdentity(ctx, nil, nil)
	if err != nil {
		return err
	}
	lokiOut, err := loki.New(ctx, loki.Args{Name: "ops", AccountId: id.AccountId})
	if err != nil {
		return err
	}
	cfg := config.New(ctx, "ops-cluster-iam")
	ref, err := pulumi.NewStackReference(ctx, "networking-stack", &pulumi.StackReferenceArgs{Name: pulumi.String(cfg.Require("networkingStackRef"))})
	if err != nil {
		return err
	}
	dbOut, err := grafanadb.New(ctx, grafanadb.Args{
		Name:             "ops",
		VpcId:            stringOutput(ref, "vpcId"),
		VpcCidr:          stringOutput(ref, "vpcCidr"),
		PrivateSubnetIds: stringArrayOutput(ref, "privateSubnetIds"),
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
	ctx.Export("lokiRoleArn", lokiOut.RoleArn)
	ctx.Export("lokiChunksBucketName", lokiOut.ChunksBucketName)
	ctx.Export("lokiRulerBucketName", lokiOut.RulerBucketName)
	ctx.Export("grafanaDbAddress", dbOut.Address)
	return nil
}
func stringArrayOutput(ref *pulumi.StackReference, key string) pulumi.StringArrayOutput {
	return ref.GetOutput(pulumi.String(key)).ApplyT(func(v any) ([]string, error) {
		return toStrings(key, v)
	}).(pulumi.StringArrayOutput)
}

// toStrings converts a stack-reference list output; a missing output (nil) is an error.
func toStrings(key string, v any) ([]string, error) {
	items, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("networking output %s: want a list of strings, got %T", key, v)
	}
	out := make([]string, len(items))
	for i, it := range items {
		s, ok := it.(string)
		if !ok {
			return nil, fmt.Errorf("networking output %s[%d]: want string, got %T", key, i, it)
		}
		out[i] = s
	}
	return out, nil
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
