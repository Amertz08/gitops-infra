package main

import (
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/clusters/pkg/eks"
	"github.com/adammertz/gitops-infra/pulumi/clusters/pkg/ingress"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/config"
)

func main() {
	pulumi.Run(func(ctx *pulumi.Context) error {
		switch ctx.Stack() {
		case "ops":
			return deployOps(ctx)
		case "qa", "prod":
			return deployApps(ctx)
		default:
			return fmt.Errorf("unknown stack: %s", ctx.Stack())
		}
	})
}

// network is what a clusters stack reads from the networking stack of the same environment.
type network struct {
	ref                               *pulumi.StackReference
	vpcId, vpcCidr                    pulumi.StringOutput
	publicSubnetIds, privateSubnetIds pulumi.StringArrayOutput
}

func readNetwork(ctx *pulumi.Context, cfg *config.Config) (*network, error) {
	ref, err := pulumi.NewStackReference(ctx, "networking-stack", &pulumi.StackReferenceArgs{
		Name: pulumi.String(cfg.Require("networkingStackRef")),
	})
	if err != nil {
		return nil, err
	}
	return &network{
		ref:              ref,
		vpcId:            ref.GetStringOutput(pulumi.String("vpcId")),
		vpcCidr:          ref.GetStringOutput(pulumi.String("vpcCidr")),
		publicSubnetIds:  stringArrayOutput(ref, "publicSubnetIds"),
		privateSubnetIds: stringArrayOutput(ref, "privateSubnetIds"),
	}, nil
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

func deployOps(ctx *pulumi.Context) error {
	cfg := config.New(ctx, "clusters")
	net, err := readNetwork(ctx, cfg)
	if err != nil {
		return err
	}

	// Read synchronously: the internal NLB creates one SG rule per CIDR.
	d, err := net.ref.GetOutputDetails("spokeVpcCidrs")
	if err != nil {
		return err
	}
	spokeCidrs, err := toStrings("spokeVpcCidrs", d.Value)
	if err != nil {
		return err
	}

	eksOut, err := eks.New(ctx, eks.Args{
		Name:             "ops",
		Role:             eks.RoleOps,
		VpcId:            net.vpcId,
		PrivateSubnetIds: net.privateSubnetIds,
		InstanceType:     cfg.Require("eksInstanceType"),
		NodeCount:        cfg.RequireInt("eksNodeCount"),
		ApiAllowedCidrs:  pulumi.StringArray{net.vpcCidr},
		ArgoCd: &eks.ArgoCdArgs{
			IdcInstanceArn: cfg.Require("argocdIdcInstanceArn"),
			IdcRegion:      cfg.Require("argocdIdcRegion"),
			AdminGroupId:   cfg.Require("argocdAdminGroupId"),
		},
	})
	if err != nil {
		return err
	}

	// Internal NLB: the ops VPC and both spokes; VPN clients arrive SNATed from the ops VPC.
	internal := pulumi.StringArray{net.vpcCidr}
	for _, c := range spokeCidrs {
		internal = append(internal, pulumi.String(c))
	}
	ingressOut, err := ingress.New(ctx, ingress.Args{
		Name:                   "ops",
		VpcId:                  net.vpcId,
		PublicSubnetIds:        net.publicSubnetIds,
		PrivateSubnetIds:       net.privateSubnetIds,
		ClusterName:            eksOut.ClusterName,
		ClusterSecurityGroupId: eksOut.ClusterSecurityGroupId,
		InternalAllowedCidrs:   internal,
	})
	if err != nil {
		return err
	}

	ctx.Export("clusterName", eksOut.ClusterName)
	ctx.Export("clusterArn", eksOut.ClusterArn)
	ctx.Export("clusterEndpoint", eksOut.ClusterEndpoint)
	ctx.Export("clusterCertificateAuthority", eksOut.ClusterCertificateAuthority)
	ctx.Export("oidcProviderArn", eksOut.OidcProviderArn)
	ctx.Export("argocdCapabilityRoleArn", eksOut.ArgoCdRoleArn)
	ctx.Export("argocdServerUrl", eksOut.ArgoCdServerUrl)
	exportIngress(ctx, ingressOut)
	ctx.Export("kubeconfig", pulumi.ToSecret(eksOut.Kubeconfig))

	return nil
}

func deployApps(ctx *pulumi.Context) error {
	env := ctx.Stack()
	clusterName := env + "-apps"
	cfg := config.New(ctx, "clusters")
	net, err := readNetwork(ctx, cfg)
	if err != nil {
		return err
	}

	opsRef, err := pulumi.NewStackReference(ctx, "ops-clusters-stack", &pulumi.StackReferenceArgs{
		Name: pulumi.String(cfg.Require("opsStackRef")),
	})
	if err != nil {
		return err
	}

	opsCidr := net.ref.GetStringOutput(pulumi.String("opsVpcCidr"))

	eksOut, err := eks.New(ctx, eks.Args{
		Name:             clusterName,
		Role:             eks.RoleApps,
		VpcId:            net.vpcId,
		PrivateSubnetIds: net.privateSubnetIds,
		InstanceType:     cfg.Require("eksInstanceType"),
		NodeCount:        cfg.RequireInt("eksNodeCount"),
		// The ops VPC: VPN clients arrive SNATed from it, and ops workloads reach apps clusters over the TGW.
		ApiAllowedCidrs: pulumi.StringArray{opsCidr},
		ArgoCdRoleArn:   opsRef.GetStringOutput(pulumi.String("argocdCapabilityRoleArn")),
	})
	if err != nil {
		return err
	}

	// Internal NLB: the cluster's own VPC plus ops (CI/CD and VPN users); the other spoke stays isolated.
	ingressOut, err := ingress.New(ctx, ingress.Args{
		Name:                   clusterName,
		VpcId:                  net.vpcId,
		PublicSubnetIds:        net.publicSubnetIds,
		PrivateSubnetIds:       net.privateSubnetIds,
		ClusterName:            eksOut.ClusterName,
		ClusterSecurityGroupId: eksOut.ClusterSecurityGroupId,
		InternalAllowedCidrs:   pulumi.StringArray{net.vpcCidr, opsCidr},
	})
	if err != nil {
		return err
	}

	ctx.Export("clusterName", eksOut.ClusterName)
	ctx.Export("clusterArn", eksOut.ClusterArn)
	ctx.Export("clusterEndpoint", eksOut.ClusterEndpoint)
	ctx.Export("clusterCertificateAuthority", eksOut.ClusterCertificateAuthority)
	ctx.Export("oidcProviderArn", eksOut.OidcProviderArn)
	exportIngress(ctx, ingressOut)
	ctx.Export("kubeconfig", pulumi.ToSecret(eksOut.Kubeconfig))

	return nil
}

func exportIngress(ctx *pulumi.Context, out *ingress.Outputs) {
	ctx.Export("publicNlbDnsName", out.PublicNlbDnsName)
	ctx.Export("internalNlbDnsName", out.InternalNlbDnsName)
	ctx.Export("publicHttpTargetGroupArn", out.PublicHttpTargetGroupArn)
	ctx.Export("publicHttpsTargetGroupArn", out.PublicHttpsTargetGroupArn)
	ctx.Export("internalHttpTargetGroupArn", out.InternalHttpTargetGroupArn)
	ctx.Export("internalHttpsTargetGroupArn", out.InternalHttpsTargetGroupArn)
	ctx.Export("lbControllerRoleArn", out.LbControllerRoleArn)
}
