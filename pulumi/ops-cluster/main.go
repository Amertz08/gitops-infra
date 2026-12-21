package main

import (
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/ops-cluster/pkg/eks"
	"github.com/adammertz/gitops-infra/pulumi/ops-cluster/pkg/ingress"
	"github.com/adammertz/gitops-infra/pulumi/ops-cluster/pkg/karpenter"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/config"
)

func main() { pulumi.Run(program) }

func program(ctx *pulumi.Context) error {
	if ctx.Stack() != "ops" {
		return fmt.Errorf("unknown stack: %s", ctx.Stack())
	}
	return deployOps(ctx)
}

// network is what the ops cluster stack reads from the networking stack.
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

// clusterIam is what the ops cluster stack reads from the IAM stack that owns its cluster roles.
type clusterIam struct {
	ref                         *pulumi.StackReference
	clusterRoleArn, nodeRoleArn pulumi.StringOutput
	externalSecretsRoleArn      pulumi.StringOutput
	ebsCsiDriverRoleArn         pulumi.StringOutput
	externalDnsRoleArn          pulumi.StringOutput

	karpenterControllerRoleArn, karpenterNodeRoleArn pulumi.StringOutput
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
		externalSecretsRoleArn: stringOutput(ref, "externalSecretsRoleArn"),
		ebsCsiDriverRoleArn:    stringOutput(ref, "ebsCsiDriverRoleArn"),
		externalDnsRoleArn:     stringOutput(ref, "externalDnsRoleArn"),

		karpenterControllerRoleArn: stringOutput(ref, "karpenterControllerRoleArn"),
		karpenterNodeRoleArn:       stringOutput(ref, "karpenterNodeRoleArn"),
	}, nil
}

// clusterObservability is what the ops cluster stack reads from the ops-cluster-observability stack that owns Loki's storage and role.
type clusterObservability struct {
	lokiRoleArn pulumi.StringOutput
}

func readObservability(ctx *pulumi.Context, cfg *config.Config) (*clusterObservability, error) {
	ref, err := pulumi.NewStackReference(ctx, "observability-stack", &pulumi.StackReferenceArgs{
		Name: pulumi.String(cfg.Require("observabilityStackRef")),
	})
	if err != nil {
		return nil, err
	}
	return &clusterObservability{lokiRoleArn: stringOutput(ref, "lokiRoleArn")}, nil
}

// dnsZones is what the ops cluster stack reads from the dns stack that owns the ops.internal private zone and the ops.adammertz.com public zone.
type dnsZones struct {
	internalZoneId, internalZoneName, publicZoneId, publicZoneName pulumi.StringOutput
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

func deployOps(ctx *pulumi.Context) error {
	cfg := config.New(ctx, "ops-cluster")
	net, err := readNetwork(ctx, cfg)
	if err != nil {
		return err
	}
	iam, err := readIam(ctx, cfg)
	if err != nil {
		return err
	}
	obs, err := readObservability(ctx, cfg)
	if err != nil {
		return err
	}
	dns, err := readDns(ctx, cfg)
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
		Name:                   "ops",
		VpcId:                  net.vpcId,
		PrivateSubnetIds:       net.privateSubnetIds,
		InstanceType:           cfg.Require("eksInstanceType"),
		NodeCount:              cfg.RequireInt("eksNodeCount"),
		ApiAllowedCidrs:        pulumi.StringArray{net.vpcCidr},
		ClusterRoleArn:         iam.clusterRoleArn,
		NodeRoleArn:            iam.nodeRoleArn,
		ExternalSecretsRoleArn: iam.externalSecretsRoleArn,
		LokiRoleArn:            obs.lokiRoleArn,
		ExternalDnsRoleArn:     iam.externalDnsRoleArn,
		EbsCsiDriverRoleArn:    iam.ebsCsiDriverRoleArn,
		ArgoCd: eks.ArgoCdArgs{
			IdcInstanceArn: cfg.Require("argocdIdcInstanceArn"),
			IdcRegion:      cfg.Require("argocdIdcRegion"),
			AdminGroupId:   cfg.Require("argocdAdminGroupId"),
			RoleArn:        stringOutput(iam.ref, "argocdCapabilityRoleArn"),
		},
	})
	if err != nil {
		return err
	}

	karpenterOut, err := karpenter.New(ctx, karpenter.Args{
		Name:              "ops",
		ClusterName:       eksOut.ClusterName,
		ControllerRoleArn: iam.karpenterControllerRoleArn,
		NodeRoleArn:       iam.karpenterNodeRoleArn,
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
		ClusterSecurityGroupId: eksOut.ClusterSecurityGroupId,
		NodeAsgName:            eksOut.NodeGroupAsgName,
		InternalAllowedCidrs:   internal,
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
	ctx.Export("argocdServerUrl", eksOut.ArgoCdServerUrl)
	ctx.Export("karpenterInterruptionQueueName", karpenterOut.InterruptionQueueName)
	exportIngress(ctx, ingressOut)
	ctx.Export("kubeconfig", pulumi.ToSecret(eksOut.Kubeconfig))

	return nil
}

func exportIngress(ctx *pulumi.Context, out *ingress.Outputs) {
	ctx.Export("publicNlbDnsName", out.PublicNlbDnsName)
	ctx.Export("internalNlbDnsName", out.InternalNlbDnsName)
}
