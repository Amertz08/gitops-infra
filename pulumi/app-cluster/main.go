package main

import (
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/app-cluster/pkg/eks"
	"github.com/adammertz/gitops-infra/pulumi/app-cluster/pkg/ingress"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/config"
)

func main() { pulumi.Run(program) }

func program(ctx *pulumi.Context) error {
	switch ctx.Stack() {
	case "qa", "prod":
		return deployApps(ctx)
	default:
		return fmt.Errorf("unknown stack: %s", ctx.Stack())
	}
}

// network is what an app cluster stack reads from the networking stack of the same environment.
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

// clusterIam is what an app cluster stack reads from the IAM stack that owns its cluster roles.
type clusterIam struct {
	ref                         *pulumi.StackReference
	clusterRoleArn, nodeRoleArn pulumi.StringOutput
	lbcRoleArn, lbcRoleName     pulumi.StringOutput
	externalSecretsRoleArn      pulumi.StringOutput
}

func readIam(ctx *pulumi.Context, cfg *config.Config) (*clusterIam, error) {
	ref, err := pulumi.NewStackReference(ctx, "iam-stack", &pulumi.StackReferenceArgs{
		Name: pulumi.String(cfg.Require("iamStackRef")),
	})
	if err != nil {
		return nil, err
	}
	return &clusterIam{
		ref:                    ref,
		clusterRoleArn:         stringOutput(ref, "clusterRoleArn"),
		nodeRoleArn:            stringOutput(ref, "nodeRoleArn"),
		lbcRoleArn:             stringOutput(ref, "lbcRoleArn"),
		lbcRoleName:            stringOutput(ref, "lbcRoleName"),
		externalSecretsRoleArn: stringOutput(ref, "externalSecretsRoleArn"),
	}, nil
}

// dnsZones is what an app cluster stack reads from the dns stack of the same environment
// (<env>.internal private zone, <env>.adammertz.com public zone).
type dnsZones struct {
	internalZoneId, internalZoneName pulumi.StringOutput
	publicZoneId, publicZoneName     pulumi.StringOutput
}

func readDns(ctx *pulumi.Context, cfg *config.Config) (*dnsZones, error) {
	ref, err := pulumi.NewStackReference(ctx, "dns-stack", &pulumi.StackReferenceArgs{
		Name: pulumi.String(cfg.Require("dnsStackRef")),
	})
	if err != nil {
		return nil, err
	}
	return &dnsZones{
		internalZoneId:   stringOutput(ref, "internalZoneId"),
		internalZoneName: stringOutput(ref, "internalZoneName"),
		publicZoneId:     stringOutput(ref, "publicZoneId"),
		publicZoneName:   stringOutput(ref, "publicZoneName"),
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

func deployApps(ctx *pulumi.Context) error {
	env := ctx.Stack()
	clusterName := env + "-apps"
	cfg := config.New(ctx, "app-cluster")
	net, err := readNetwork(ctx, cfg)
	if err != nil {
		return err
	}
	iam, err := readIam(ctx, cfg)
	if err != nil {
		return err
	}

	dns, err := readDns(ctx, cfg)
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
		VpcId:            net.vpcId,
		PrivateSubnetIds: net.privateSubnetIds,
		InstanceType:     cfg.Require("eksInstanceType"),
		NodeCount:        cfg.RequireInt("eksNodeCount"),
		// The ops VPC: VPN clients arrive SNATed from it, and ops workloads reach apps clusters over the TGW.
		ApiAllowedCidrs:        pulumi.StringArray{opsCidr},
		ClusterRoleArn:         iam.clusterRoleArn,
		NodeRoleArn:            iam.nodeRoleArn,
		ExternalSecretsRoleArn: iam.externalSecretsRoleArn,
		ArgoCdRoleArn:          stringOutput(opsIamRef, "argocdCapabilityRoleArn"),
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
		InternalZoneId:         dns.internalZoneId,
		InternalZoneName:       dns.internalZoneName,
		PublicZoneId:           dns.publicZoneId,
		PublicZoneName:         dns.publicZoneName,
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
