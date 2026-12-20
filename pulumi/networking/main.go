package main

import (
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/networking/pkg/certs"
	"github.com/adammertz/gitops-infra/pulumi/networking/pkg/eks"
	"github.com/adammertz/gitops-infra/pulumi/networking/pkg/ingress"
	"github.com/adammertz/gitops-infra/pulumi/networking/pkg/tgw"
	"github.com/adammertz/gitops-infra/pulumi/networking/pkg/vpc"
	"github.com/adammertz/gitops-infra/pulumi/networking/pkg/vpn"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/config"
)

func main() {
	pulumi.Run(func(ctx *pulumi.Context) error {
		switch ctx.Stack() {
		case "ops":
			return deployOps(ctx)
		case "qa", "prod":
			return deploySpoke(ctx)
		default:
			return fmt.Errorf("unknown stack: %s", ctx.Stack())
		}
	})
}

// newVpc builds the VPC for a stack from the networking config.
func newVpc(ctx *pulumi.Context, cfg *config.Config, env string) (*vpc.Outputs, error) {
	var azs, publicCidrs, privateCidrs, tgwCidrs []string
	cfg.RequireObject("availabilityZones", &azs)
	cfg.RequireObject("publicSubnetCidrs", &publicCidrs)
	cfg.RequireObject("privateSubnetCidrs", &privateCidrs)
	cfg.RequireObject("tgwSubnetCidrs", &tgwCidrs)

	return vpc.New(ctx, vpc.Args{
		Env:                env,
		CidrBlock:          cfg.Require("vpcCidr"),
		AvailabilityZones:  azs,
		PublicSubnetCidrs:  publicCidrs,
		PrivateSubnetCidrs: privateCidrs,
		TgwSubnetCidrs:     tgwCidrs,
		NatGatewayCount:    cfg.RequireInt("natGatewayCount"),
	})
}

func toInputs(ss []string) []pulumi.StringInput {
	out := make([]pulumi.StringInput, len(ss))
	for i, s := range ss {
		out[i] = pulumi.String(s)
	}
	return out
}

func deployOps(ctx *pulumi.Context) error {
	cfg := config.New(ctx, "networking")

	vpcOut, err := newVpc(ctx, cfg, "ops")
	if err != nil {
		return err
	}

	eksOut, err := eks.New(ctx, eks.Args{
		Name:             "ops",
		Role:             eks.RoleOps,
		VpcId:            vpcOut.VpcId,
		PrivateSubnetIds: vpcOut.PrivateSubnetIds,
		InstanceType:     cfg.Require("eksInstanceType"),
		NodeCount:        cfg.RequireInt("eksNodeCount"),
		ApiAllowedCidrs:  pulumi.StringArray{pulumi.String(cfg.Require("vpcCidr"))},
		ArgoCd: &eks.ArgoCdArgs{
			IdcInstanceArn: cfg.Require("argocdIdcInstanceArn"),
			IdcRegion:      cfg.Require("argocdIdcRegion"),
			AdminGroupId:   cfg.Require("argocdAdminGroupId"),
		},
	})
	if err != nil {
		return err
	}

	var spokeCidrs []string
	cfg.RequireObject("spokeVpcCidrs", &spokeCidrs)

	// Internal NLB: the ops VPC and both spokes; VPN clients arrive SNATed from the ops VPC.
	ingressOut, err := ingress.New(ctx, ingress.Args{
		Name:                   "ops",
		VpcId:                  vpcOut.VpcId,
		PublicSubnetIds:        vpcOut.PublicSubnetIds,
		PrivateSubnetIds:       vpcOut.PrivateSubnetIds,
		ClusterName:            eksOut.ClusterName,
		ClusterSecurityGroupId: eksOut.ClusterSecurityGroupId,
		InternalAllowedCidrs:   pulumi.StringArray(toInputs(append([]string{cfg.Require("vpcCidr")}, spokeCidrs...))),
	})
	if err != nil {
		return err
	}

	tgwOut, err := tgw.NewTransitGateway(ctx)
	if err != nil {
		return err
	}

	err = tgw.NewVpcAttachment(ctx, "ops-tgw-attach", tgw.VpcAttachmentArgs{
		TgwId:                    tgwOut.TgwId,
		VpcId:                    vpcOut.VpcId,
		TgwSubnetIds:             vpcOut.TgwSubnetIds,
		PrivateRouteTableIds:     vpcOut.PrivateRouteTableIds,
		DestinationCidrs:         toInputs(spokeCidrs),
		AssociationRouteTableId:  tgwOut.HubRouteTableId,
		PropagationRouteTableIds: []pulumi.StringInput{tgwOut.SpokeRouteTableId},
	})
	if err != nil {
		return err
	}

	certsOut, err := certs.New(ctx, "ops")
	if err != nil {
		return err
	}

	resolver, err := vpc.ResolverIP(cfg.Require("vpcCidr"))
	if err != nil {
		return err
	}

	vpnOut, err := vpn.New(ctx, vpn.Args{
		Env:              "ops",
		VpcId:            vpcOut.VpcId,
		PrivateSubnetIds: vpcOut.PrivateSubnetIds,
		ServerCertArn:    certsOut.ServerCertArn,
		ClientCaArn:      certsOut.ClientCaArn,
		ClientCidr:       cfg.Require("vpnClientCidr"),
		AuthorizedCidrs:  append([]string{cfg.Require("vpcCidr")}, spokeCidrs...),
		SpokeVpcCidrs:    spokeCidrs,
		DnsServers:       []string{resolver},
	})
	if err != nil {
		return err
	}

	ctx.Export("vpcId", vpcOut.VpcId)
	ctx.Export("vpcCidr", pulumi.String(cfg.Require("vpcCidr")))
	ctx.Export("publicSubnetIds", vpcOut.PublicSubnetIds)
	ctx.Export("privateSubnetIds", vpcOut.PrivateSubnetIds)
	ctx.Export("clusterName", eksOut.ClusterName)
	ctx.Export("clusterArn", eksOut.ClusterArn)
	ctx.Export("clusterEndpoint", eksOut.ClusterEndpoint)
	ctx.Export("clusterCertificateAuthority", eksOut.ClusterCertificateAuthority)
	ctx.Export("oidcProviderArn", eksOut.OidcProviderArn)
	ctx.Export("argocdCapabilityRoleArn", eksOut.ArgoCdRoleArn)
	ctx.Export("argocdServerUrl", eksOut.ArgoCdServerUrl)
	exportIngress(ctx, ingressOut)
	ctx.Export("transitGatewayId", tgwOut.TgwId)
	ctx.Export("tgwHubRouteTableId", tgwOut.HubRouteTableId)
	ctx.Export("tgwSpokeRouteTableId", tgwOut.SpokeRouteTableId)
	ctx.Export("vpnEndpointId", vpnOut.EndpointId)
	ctx.Export("vpnClientConfig", pulumi.ToSecret(vpn.ClientConfig(vpnOut.DnsName, certsOut.CaCertPem, certsOut.ClientCertPem, certsOut.ClientKeyPem)))
	ctx.Export("kubeconfig", pulumi.ToSecret(eksOut.Kubeconfig))

	return nil
}

func deploySpoke(ctx *pulumi.Context) error {
	env := ctx.Stack()
	clusterName := env + "-apps"
	cfg := config.New(ctx, "networking")

	vpcOut, err := newVpc(ctx, cfg, env)
	if err != nil {
		return err
	}

	opsRef, err := pulumi.NewStackReference(ctx, "ops-stack", &pulumi.StackReferenceArgs{
		Name: pulumi.String(cfg.Require("opsStackRef")),
	})
	if err != nil {
		return err
	}

	argocdRoleArn := opsRef.GetStringOutput(pulumi.String("argocdCapabilityRoleArn"))
	opsCidr := opsRef.GetStringOutput(pulumi.String("vpcCidr"))

	eksOut, err := eks.New(ctx, eks.Args{
		Name:             clusterName,
		Role:             eks.RoleApps,
		VpcId:            vpcOut.VpcId,
		PrivateSubnetIds: vpcOut.PrivateSubnetIds,
		InstanceType:     cfg.Require("eksInstanceType"),
		NodeCount:        cfg.RequireInt("eksNodeCount"),
		// The ops VPC: VPN clients arrive SNATed from it, and ops workloads reach spokes over the TGW.
		ApiAllowedCidrs: pulumi.StringArray{opsCidr},
		ArgoCdRoleArn:   argocdRoleArn,
	})
	if err != nil {
		return err
	}

	// Internal NLB: the spoke's own VPC plus ops (CI/CD and VPN users); the other spoke stays isolated.
	ingressOut, err := ingress.New(ctx, ingress.Args{
		Name:                   clusterName,
		VpcId:                  vpcOut.VpcId,
		PublicSubnetIds:        vpcOut.PublicSubnetIds,
		PrivateSubnetIds:       vpcOut.PrivateSubnetIds,
		ClusterName:            eksOut.ClusterName,
		ClusterSecurityGroupId: eksOut.ClusterSecurityGroupId,
		InternalAllowedCidrs:   pulumi.StringArray{pulumi.String(cfg.Require("vpcCidr")), opsCidr},
	})
	if err != nil {
		return err
	}

	tgwId := opsRef.GetStringOutput(pulumi.String("transitGatewayId"))
	hubRtId := opsRef.GetStringOutput(pulumi.String("tgwHubRouteTableId"))
	spokeRtId := opsRef.GetStringOutput(pulumi.String("tgwSpokeRouteTableId"))

	err = tgw.NewVpcAttachment(ctx, fmt.Sprintf("%s-tgw-attach", env), tgw.VpcAttachmentArgs{
		TgwId:                tgwId,
		VpcId:                vpcOut.VpcId,
		TgwSubnetIds:         vpcOut.TgwSubnetIds,
		PrivateRouteTableIds: vpcOut.PrivateRouteTableIds,
		// Spokes route only to ops; VPN client traffic arrives SNAT'd to the VPN ENI inside ops, so the client CIDR needs no route.
		DestinationCidrs:         []pulumi.StringInput{opsCidr},
		AssociationRouteTableId:  spokeRtId,
		PropagationRouteTableIds: []pulumi.StringInput{hubRtId},
	})
	if err != nil {
		return err
	}

	ctx.Export("vpcId", vpcOut.VpcId)
	ctx.Export("vpcCidr", pulumi.String(cfg.Require("vpcCidr")))
	ctx.Export("publicSubnetIds", vpcOut.PublicSubnetIds)
	ctx.Export("privateSubnetIds", vpcOut.PrivateSubnetIds)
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
