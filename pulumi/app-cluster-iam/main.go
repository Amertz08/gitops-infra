package main

import (
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/app-cluster-iam/pkg/roles"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

func main() {
	pulumi.Run(program)
}

func program(ctx *pulumi.Context) error {
	switch ctx.Stack() {
	case "qa", "prod":
		out, err := roles.New(ctx, roles.Args{Name: ctx.Stack() + "-apps"})
		if err != nil {
			return err
		}
		ctx.Export("clusterRoleArn", out.ClusterRoleArn)
		ctx.Export("nodeRoleArn", out.NodeRoleArn)
		ctx.Export("lbcRoleArn", out.LbcRoleArn)
		ctx.Export("lbcRoleName", out.LbcRoleName)
		return nil
	default:
		return fmt.Errorf("unknown stack: %s", ctx.Stack())
	}
}
