package tgw

import (
	"fmt"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2transitgateway"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

type TransitGatewayOutputs struct {
	TgwId pulumi.IDOutput
	// HubRouteTableId is associated with the ops attachment; qa and prod propagate into it.
	HubRouteTableId pulumi.IDOutput
	// SpokeRouteTableId is associated with the qa and prod attachments; only ops propagates into it,
	// so spokes have no route to each other.
	SpokeRouteTableId pulumi.IDOutput
}

type VpcAttachmentArgs struct {
	Env string
	// TgwId accepts both pulumi.IDOutput and pulumi.StringOutput.
	TgwId                pulumi.StringInput
	VpcId                pulumi.StringInput
	PrivateSubnetIds     pulumi.StringArrayInput
	PrivateRouteTableIds pulumi.StringArrayOutput
	// DestinationCidrs are added as routes in each private route table pointing to the TGW.
	// Pass the CIDRs of all other VPCs (and the VPN client CIDR for spoke stacks).
	DestinationCidrs []string
	// AssociationRouteTableId is the TGW route table this attachment's traffic is routed by.
	AssociationRouteTableId pulumi.StringInput
	// PropagationRouteTableIds are the TGW route tables that learn this VPC's CIDR.
	PropagationRouteTableIds []pulumi.StringInput
}

// NewTransitGateway creates the Transit Gateway. Call this only from the ops stack.
func NewTransitGateway(ctx *pulumi.Context, env string, opts ...pulumi.ResourceOption) (*TransitGatewayOutputs, error) {
	tgw, err := ec2transitgateway.NewTransitGateway(ctx, "main-tgw", &ec2transitgateway.TransitGatewayArgs{
		DefaultRouteTableAssociation: pulumi.String("disable"),
		DefaultRouteTablePropagation: pulumi.String("disable"),
		Tags: pulumi.StringMap{
			"Environment": pulumi.String(env),
			"ManagedBy":   pulumi.String("Pulumi"),
			"Name":        pulumi.String("main-tgw"),
		},
	}, opts...)
	if err != nil {
		return nil, err
	}

	hubRt, err := ec2transitgateway.NewRouteTable(ctx, "tgw-hub-rt", &ec2transitgateway.RouteTableArgs{
		TransitGatewayId: tgw.ID(),
		Tags: pulumi.StringMap{
			"Environment": pulumi.String(env),
			"ManagedBy":   pulumi.String("Pulumi"),
			"Name":        pulumi.String("tgw-hub-rt"),
		},
	}, opts...)
	if err != nil {
		return nil, err
	}

	spokeRt, err := ec2transitgateway.NewRouteTable(ctx, "tgw-spoke-rt", &ec2transitgateway.RouteTableArgs{
		TransitGatewayId: tgw.ID(),
		Tags: pulumi.StringMap{
			"Environment": pulumi.String(env),
			"ManagedBy":   pulumi.String("Pulumi"),
			"Name":        pulumi.String("tgw-spoke-rt"),
		},
	}, opts...)
	if err != nil {
		return nil, err
	}

	return &TransitGatewayOutputs{
		TgwId:             tgw.ID(),
		HubRouteTableId:   hubRt.ID(),
		SpokeRouteTableId: spokeRt.ID(),
	}, nil
}

// NewVpcAttachment attaches a VPC to the Transit Gateway and injects TGW routes into the
// VPC's private route tables for each destination CIDR.
func NewVpcAttachment(ctx *pulumi.Context, name string, args VpcAttachmentArgs, opts ...pulumi.ResourceOption) error {
	attachment, err := ec2transitgateway.NewVpcAttachment(ctx, name, &ec2transitgateway.VpcAttachmentArgs{
		TransitGatewayId: args.TgwId,
		VpcId:            args.VpcId,
		SubnetIds:        args.PrivateSubnetIds,
		TransitGatewayDefaultRouteTableAssociation: pulumi.Bool(false),
		TransitGatewayDefaultRouteTablePropagation: pulumi.Bool(false),
		Tags: pulumi.StringMap{
			"Environment": pulumi.String(args.Env),
			"ManagedBy":   pulumi.String("Pulumi"),
			"Name":        pulumi.String(name),
		},
	}, opts...)
	if err != nil {
		return err
	}

	_, err = ec2transitgateway.NewRouteTableAssociation(ctx, fmt.Sprintf("%s-rt-assoc", name), &ec2transitgateway.RouteTableAssociationArgs{
		TransitGatewayAttachmentId: attachment.ID(),
		TransitGatewayRouteTableId: args.AssociationRouteTableId,
	}, opts...)
	if err != nil {
		return err
	}

	for i, rtId := range args.PropagationRouteTableIds {
		_, err = ec2transitgateway.NewRouteTablePropagation(ctx, fmt.Sprintf("%s-rt-prop-%d", name, i), &ec2transitgateway.RouteTablePropagationArgs{
			TransitGatewayAttachmentId: attachment.ID(),
			TransitGatewayRouteTableId: rtId,
		}, opts...)
		if err != nil {
			return err
		}
	}

	attachOpts := append(opts, pulumi.DependsOn([]pulumi.Resource{attachment}))

	// Add a route for each destination CIDR in each private route table.
	// Two AZs → two private route tables, indexed 0 and 1.
	rtIds := [2]pulumi.StringOutput{
		args.PrivateRouteTableIds.Index(pulumi.Int(0)),
		args.PrivateRouteTableIds.Index(pulumi.Int(1)),
	}
	for i, cidr := range args.DestinationCidrs {
		for j, rtId := range rtIds {
			_, err = ec2.NewRoute(ctx, fmt.Sprintf("%s-tgw-route-%d-%d", name, i, j), &ec2.RouteArgs{
				RouteTableId:         rtId,
				DestinationCidrBlock: pulumi.String(cidr),
				TransitGatewayId:     attachment.TransitGatewayId.ToStringPtrOutput(),
			}, attachOpts...)
			if err != nil {
				return err
			}
		}
	}

	return nil
}
