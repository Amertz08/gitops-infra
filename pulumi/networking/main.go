package main

import (
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/networking/pkg/certs"
	"github.com/adammertz/gitops-infra/pulumi/networking/pkg/eks"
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

func deployOps(ctx *pulumi.Context) error {
	cfg := config.New(ctx, "networking")

	var azs, publicCidrs, privateCidrs []string
	cfg.RequireObject("availabilityZones", &azs)
	cfg.RequireObject("publicSubnetCidrs", &publicCidrs)
	cfg.RequireObject("privateSubnetCidrs", &privateCidrs)

	vpcOut, err := vpc.New(ctx, vpc.Args{
		Env:                "ops",
		CidrBlock:          cfg.Require("vpcCidr"),
		AvailabilityZones:  azs,
		PublicSubnetCidrs:  publicCidrs,
		PrivateSubnetCidrs: privateCidrs,
	})
	if err != nil {
		return err
	}

	eksOut, err := eks.New(ctx, eks.Args{
		Env:              "ops",
		VpcId:            vpcOut.VpcId,
		PrivateSubnetIds: vpcOut.PrivateSubnetIds,
		InstanceType:     cfg.Require("eksInstanceType"),
		NodeCount:        cfg.RequireInt("eksNodeCount"),
		ApiAllowedCidrs:  []string{cfg.Require("vpcCidr")},
		ArgoCd: &eks.ArgoCdArgs{
			IdcInstanceArn: cfg.Require("argocdIdcInstanceArn"),
			IdcRegion:      cfg.Require("argocdIdcRegion"),
			AdminGroupId:   cfg.Require("argocdAdminGroupId"),
		},
	})
	if err != nil {
		return err
	}

	tgwOut, err := tgw.NewTransitGateway(ctx, "ops")
	if err != nil {
		return err
	}

	err = tgw.NewVpcAttachment(ctx, "ops-tgw-attach", tgw.VpcAttachmentArgs{
		Env:                      "ops",
		TgwId:                    tgwOut.TgwId,
		VpcId:                    vpcOut.VpcId,
		PrivateSubnetIds:         vpcOut.PrivateSubnetIds,
		PrivateRouteTableIds:     vpcOut.PrivateRouteTableIds,
		DestinationCidrs:         []string{"10.1.0.0/16", "10.2.0.0/16"},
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

	vpnOut, err := vpn.New(ctx, vpn.Args{
		Env:              "ops",
		VpcId:            vpcOut.VpcId,
		PrivateSubnetIds: vpcOut.PrivateSubnetIds,
		ServerCertArn:    certsOut.ServerCertArn,
		ClientCaArn:      certsOut.ClientCaArn,
		ClientCidr:       cfg.Require("vpnClientCidr"),
		AuthorizedCidr:   "10.0.0.0/8",
		SpokeVpcCidrs:    []string{"10.1.0.0/16", "10.2.0.0/16"},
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
	ctx.Export("transitGatewayId", tgwOut.TgwId)
	ctx.Export("tgwHubRouteTableId", tgwOut.HubRouteTableId)
	ctx.Export("tgwSpokeRouteTableId", tgwOut.SpokeRouteTableId)
	ctx.Export("vpnEndpointId", vpnOut.EndpointId)
	ctx.Export("kubeconfig", pulumi.ToSecret(eksOut.Kubeconfig))

	return nil
}

func deploySpoke(ctx *pulumi.Context) error {
	env := ctx.Stack()
	cfg := config.New(ctx, "networking")

	var azs, publicCidrs, privateCidrs []string
	cfg.RequireObject("availabilityZones", &azs)
	cfg.RequireObject("publicSubnetCidrs", &publicCidrs)
	cfg.RequireObject("privateSubnetCidrs", &privateCidrs)

	vpcOut, err := vpc.New(ctx, vpc.Args{
		Env:                env,
		CidrBlock:          cfg.Require("vpcCidr"),
		AvailabilityZones:  azs,
		PublicSubnetCidrs:  publicCidrs,
		PrivateSubnetCidrs: privateCidrs,
	})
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

	eksOut, err := eks.New(ctx, eks.Args{
		Env:              env,
		VpcId:            vpcOut.VpcId,
		PrivateSubnetIds: vpcOut.PrivateSubnetIds,
		InstanceType:     cfg.Require("eksInstanceType"),
		NodeCount:        cfg.RequireInt("eksNodeCount"),
		// The ops VPC: VPN clients arrive SNATed from it, and ops workloads reach spokes over the TGW.
		ApiAllowedCidrs: []string{"10.0.0.0/16"},
		ArgoCdRoleArn:   argocdRoleArn,
	})
	if err != nil {
		return err
	}

	tgwId := opsRef.GetStringOutput(pulumi.String("transitGatewayId"))
	hubRtId := opsRef.GetStringOutput(pulumi.String("tgwHubRouteTableId"))
	spokeRtId := opsRef.GetStringOutput(pulumi.String("tgwSpokeRouteTableId"))

	err = tgw.NewVpcAttachment(ctx, fmt.Sprintf("%s-tgw-attach", env), tgw.VpcAttachmentArgs{
		Env:                  env,
		TgwId:                tgwId,
		VpcId:                vpcOut.VpcId,
		PrivateSubnetIds:     vpcOut.PrivateSubnetIds,
		PrivateRouteTableIds: vpcOut.PrivateRouteTableIds,
		// Spokes route only to ops and the VPN client range; never to the other spoke.
		DestinationCidrs:         []string{"10.0.0.0/16", "172.16.0.0/22"},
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

	return nil
}
