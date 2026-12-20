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

// clusterIam is what a clusters stack reads from the IAM stack that owns its cluster roles.
type clusterIam struct {
	ref                         *pulumi.StackReference
	clusterRoleArn, nodeRoleArn pulumi.StringOutput
	lbcRoleArn, lbcRoleName     pulumi.StringOutput
}

func readIam(ctx *pulumi.Context, cfg *config.Config) (*clusterIam, error) {
	ref, err := pulumi.NewStackReference(ctx, "iam-stack", &pulumi.StackReferenceArgs{
		Name: pulumi.String(cfg.Require("iamStackRef")),
	})
	if err != nil {
		return nil, err
	}
	return &clusterIam{
		ref:            ref,
		clusterRoleArn: stringOutput(ref, "clusterRoleArn"),
		nodeRoleArn:    stringOutput(ref, "nodeRoleArn"),
		lbcRoleArn:     stringOutput(ref, "lbcRoleArn"),
		lbcRoleName:    stringOutput(ref, "lbcRoleName"),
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

func deployOps(ctx *pulumi.Context) error {
	cfg := config.New(ctx, "clusters")
	net, err := readNetwork(ctx, cfg)
	if err != nil {
		return err
	}
	iam, err := readIam(ctx, cfg)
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
		ClusterRoleArn:   iam.clusterRoleArn,
		NodeRoleArn:      iam.nodeRoleArn,
		ArgoCd: &eks.ArgoCdArgs{
			IdcInstanceArn: cfg.Require("argocdIdcInstanceArn"),
			IdcRegion:      cfg.Require("argocdIdcRegion"),
			AdminGroupId:   cfg.Require("argocdAdminGroupId"),
			RoleArn:        stringOutput(iam.ref, "argocdCapabilityRoleArn"),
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
		LbControllerRoleArn:    iam.lbcRoleArn,
		LbControllerRoleName:   iam.lbcRoleName,
	})
	if err != nil {
		return err
	}

	ctx.Export("clusterName", eksOut.ClusterName)
	ctx.Export("clusterArn", eksOut.ClusterArn)
	ctx.Export("clusterEndpoint", eksOut.ClusterEndpoint)
	ctx.Export("clusterCertificateAuthority", eksOut.ClusterCertificateAuthority)
	ctx.Export("oidcProviderArn", eksOut.OidcProviderArn)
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
	iam, err := readIam(ctx, cfg)
	if err != nil {
		return err
	}

	opsIamRef, err := pulumi.NewStackReference(ctx, "ops-iam-stack", &pulumi.StackReferenceArgs{
		Name: pulumi.String(cfg.Require("opsIamStackRef")),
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
		ClusterRoleArn:  iam.clusterRoleArn,
		NodeRoleArn:     iam.nodeRoleArn,
		ArgoCdRoleArn:   stringOutput(opsIamRef, "argocdCapabilityRoleArn"),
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
		LbControllerRoleArn:    iam.lbcRoleArn,
		LbControllerRoleName:   iam.lbcRoleName,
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
}
