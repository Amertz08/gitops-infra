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
	out, err := roles.New(ctx, roles.Args{Name: "ops", Region: config.New(ctx, "aws").Require("region")})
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
	return nil
}
