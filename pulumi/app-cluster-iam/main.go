package main

import (
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/app-cluster-iam/pkg/roles"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/config"
)

func main() {
	pulumi.Run(program)
}

func program(ctx *pulumi.Context) error {
	switch ctx.Stack() {
	case "qa", "prod":
		cfg := config.New(ctx, "app-cluster-iam")
		opsIamRef, err := pulumi.NewStackReference(ctx, "ops-iam-stack", &pulumi.StackReferenceArgs{
			Name: pulumi.String(cfg.Require("opsIamStackRef")),
		})
		if err != nil {
			return err
		}
		out, err := roles.New(ctx, roles.Args{
			Name:                      ctx.Stack() + "-apps",
			OpsExternalSecretsRoleArn: stringOutput(opsIamRef, "externalSecretsRoleArn"),
		})
		if err != nil {
			return err
		}
		ctx.Export("clusterRoleArn", out.ClusterRoleArn)
		ctx.Export("nodeRoleArn", out.NodeRoleArn)
		ctx.Export("lbcRoleArn", out.LbcRoleArn)
		ctx.Export("lbcRoleName", out.LbcRoleName)
		ctx.Export("externalSecretsRoleArn", out.ExternalSecretsRoleArn)
		return nil
	default:
		return fmt.Errorf("unknown stack: %s", ctx.Stack())
	}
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
