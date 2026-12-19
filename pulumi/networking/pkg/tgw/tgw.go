package tgw

import (
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/networking/pkg/tags"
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
	// TgwId accepts both pulumi.IDOutput and pulumi.StringOutput.
	TgwId pulumi.StringInput
	VpcId pulumi.StringInput
	// TgwSubnetIds are the dedicated TGW attachment subnets, one per AZ.
	TgwSubnetIds         pulumi.StringArrayInput
	PrivateRouteTableIds pulumi.StringArray
	// DestinationCidrs are CIDRs reachable via the TGW; each gets a route in every private route table.
	DestinationCidrs []pulumi.StringInput
	// AssociationRouteTableId is the TGW route table this attachment's traffic is routed by.
	AssociationRouteTableId pulumi.StringInput
	// PropagationRouteTableIds are the TGW route tables that learn this VPC's CIDR.
	PropagationRouteTableIds []pulumi.StringInput
}

// NewTransitGateway creates the Transit Gateway. Call this only from the ops stack.
func NewTransitGateway(ctx *pulumi.Context, opts ...pulumi.ResourceOption) (*TransitGatewayOutputs, error) {
	tgw, err := ec2transitgateway.NewTransitGateway(ctx, "main-tgw", &ec2transitgateway.TransitGatewayArgs{
		DefaultRouteTableAssociation: pulumi.String("disable"),
		DefaultRouteTablePropagation: pulumi.String("disable"),
		Tags:                         tags.Name("main-tgw"),
	}, opts...)
	if err != nil {
		return nil, err
	}

	hubRt, err := ec2transitgateway.NewRouteTable(ctx, "tgw-hub-rt", &ec2transitgateway.RouteTableArgs{
		TransitGatewayId: tgw.ID(),
		Tags:             tags.Name("tgw-hub-rt"),
	}, opts...)
	if err != nil {
		return nil, err
	}

	spokeRt, err := ec2transitgateway.NewRouteTable(ctx, "tgw-spoke-rt", &ec2transitgateway.RouteTableArgs{
		TransitGatewayId: tgw.ID(),
		Tags:             tags.Name("tgw-spoke-rt"),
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
	// AWS allows one attachment subnet per AZ, so changing subnets can't happen in place.
	replaceOpts := append(opts, pulumi.ReplaceOnChanges([]string{"subnetIds"}), pulumi.DeleteBeforeReplace(true))
	attachment, err := ec2transitgateway.NewVpcAttachment(ctx, name, &ec2transitgateway.VpcAttachmentArgs{
		TransitGatewayId: args.TgwId,
		VpcId:            args.VpcId,
		SubnetIds:        args.TgwSubnetIds,
		TransitGatewayDefaultRouteTableAssociation: pulumi.Bool(false),
		TransitGatewayDefaultRouteTablePropagation: pulumi.Bool(false),
		Tags: tags.Name(name),
	}, replaceOpts...)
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
	for i, cidr := range args.DestinationCidrs {
		for j, rtId := range args.PrivateRouteTableIds {
			_, err = ec2.NewRoute(ctx, fmt.Sprintf("%s-tgw-route-%d-%d", name, i, j), &ec2.RouteArgs{
				RouteTableId:         rtId,
				DestinationCidrBlock: cidr,
				TransitGatewayId:     attachment.TransitGatewayId.ToStringPtrOutput(),
			}, attachOpts...)
			if err != nil {
				return err
			}
		}
	}

	return nil
}
