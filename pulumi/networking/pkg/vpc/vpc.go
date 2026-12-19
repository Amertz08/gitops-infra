package vpc

import (
	"encoding/json"
	"fmt"
	"net/netip"

	"github.com/adammertz/gitops-infra/pulumi/networking/pkg/tags"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

type Args struct {
	Env                string
	CidrBlock          string
	AvailabilityZones  []string
	PublicSubnetCidrs  []string
	PrivateSubnetCidrs []string
	// TgwSubnetCidrs are dedicated /28 subnets for TGW attachments, one per AZ.
	TgwSubnetCidrs []string
	// NatGatewayCount is how many NAT gateways to create; private subnets share them round-robin.
	NatGatewayCount int
}

type Outputs struct {
	VpcId                pulumi.IDOutput
	PublicSubnetIds      pulumi.StringArray
	PrivateSubnetIds     pulumi.StringArray
	PrivateRouteTableIds pulumi.StringArray
	TgwSubnetIds         pulumi.StringArray
}

// ResolverIP returns the Amazon-provided DNS resolver address (VPC base + 2).
func ResolverIP(cidr string) (string, error) {
	p, err := netip.ParsePrefix(cidr)
	if err != nil {
		return "", fmt.Errorf("parsing vpc cidr %q: %w", cidr, err)
	}
	return p.Masked().Addr().Next().Next().String(), nil
}

func New(ctx *pulumi.Context, args Args, opts ...pulumi.ResourceOption) (*Outputs, error) {
	env := args.Env

	if len(args.AvailabilityZones) < 2 {
		return nil, fmt.Errorf("%s: need at least 2 availabilityZones, got %d", env, len(args.AvailabilityZones))
	}
	want := len(args.AvailabilityZones)
	for _, l := range []struct {
		key   string
		cidrs []string
	}{
		{"publicSubnetCidrs", args.PublicSubnetCidrs},
		{"privateSubnetCidrs", args.PrivateSubnetCidrs},
		{"tgwSubnetCidrs", args.TgwSubnetCidrs},
	} {
		if len(l.cidrs) != want {
			return nil, fmt.Errorf("%s: %s has %d entries, want %d (one per availability zone)", env, l.key, len(l.cidrs), want)
		}
	}
	if args.NatGatewayCount < 1 || args.NatGatewayCount > want {
		return nil, fmt.Errorf("%s: natGatewayCount must be between 1 and %d, got %d", env, want, args.NatGatewayCount)
	}

	v, err := ec2.NewVpc(ctx, fmt.Sprintf("%s-vpc", env), &ec2.VpcArgs{
		CidrBlock:          pulumi.String(args.CidrBlock),
		EnableDnsHostnames: pulumi.Bool(true),
		EnableDnsSupport:   pulumi.Bool(true),
		Tags:               tags.Name(fmt.Sprintf("%s-vpc", env)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	// Strip all rules from the default security group; nothing uses it.
	_, err = ec2.NewDefaultSecurityGroup(ctx, fmt.Sprintf("%s-default-sg", env), &ec2.DefaultSecurityGroupArgs{
		VpcId: v.ID(),
		Tags:  tags.Name(fmt.Sprintf("%s-default-sg", env)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	igw, err := ec2.NewInternetGateway(ctx, fmt.Sprintf("%s-igw", env), &ec2.InternetGatewayArgs{
		VpcId: v.ID(),
		Tags:  tags.Name(fmt.Sprintf("%s-igw", env)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	// Public subnets
	publicSubnets := make([]*ec2.Subnet, len(args.PublicSubnetCidrs))
	for i, cidr := range args.PublicSubnetCidrs {
		s, err := ec2.NewSubnet(ctx, fmt.Sprintf("%s-public-subnet-%d", env, i), &ec2.SubnetArgs{
			VpcId:               v.ID(),
			CidrBlock:           pulumi.String(cidr),
			AvailabilityZone:    pulumi.String(args.AvailabilityZones[i]),
			MapPublicIpOnLaunch: pulumi.Bool(true),
			Tags:                tags.Name(fmt.Sprintf("%s-public-%s", env, args.AvailabilityZones[i])),
		}, opts...)
		if err != nil {
			return nil, err
		}
		publicSubnets[i] = s
	}

	// NAT gateways, one per NatGatewayCount, each in its public subnet.
	natGateways := make([]*ec2.NatGateway, args.NatGatewayCount)
	natOpts := append(opts, pulumi.DependsOn([]pulumi.Resource{igw}))
	for i := range args.NatGatewayCount {
		eip, err := ec2.NewEip(ctx, fmt.Sprintf("%s-eip-%d", env, i), &ec2.EipArgs{
			Domain: pulumi.String("vpc"),
			Tags:   tags.Name(fmt.Sprintf("%s-nat-eip-%d", env, i)),
		}, opts...)
		if err != nil {
			return nil, err
		}

		nat, err := ec2.NewNatGateway(ctx, fmt.Sprintf("%s-nat-%d", env, i), &ec2.NatGatewayArgs{
			SubnetId:     publicSubnets[i].ID(),
			AllocationId: eip.ID(),
			Tags:         tags.Name(fmt.Sprintf("%s-nat-%d", env, i)),
		}, natOpts...)
		if err != nil {
			return nil, err
		}
		natGateways[i] = nat
	}

	// Public route table — single, shared across all public subnets
	publicRt, err := ec2.NewRouteTable(ctx, fmt.Sprintf("%s-public-rt", env), &ec2.RouteTableArgs{
		VpcId: v.ID(),
		Tags:  tags.Name(fmt.Sprintf("%s-public-rt", env)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	_, err = ec2.NewRoute(ctx, fmt.Sprintf("%s-public-igw-route", env), &ec2.RouteArgs{
		RouteTableId:         publicRt.ID(),
		DestinationCidrBlock: pulumi.String("0.0.0.0/0"),
		GatewayId:            igw.ID(),
	}, opts...)
	if err != nil {
		return nil, err
	}

	for i, s := range publicSubnets {
		_, err = ec2.NewRouteTableAssociation(ctx, fmt.Sprintf("%s-public-rta-%d", env, i), &ec2.RouteTableAssociationArgs{
			SubnetId:     s.ID(),
			RouteTableId: publicRt.ID(),
		}, opts...)
		if err != nil {
			return nil, err
		}
	}

	// Private subnets and route tables — one per AZ, default route via a NAT gateway (round-robin).
	privateSubnets := make([]*ec2.Subnet, len(args.PrivateSubnetCidrs))
	privateRts := make([]*ec2.RouteTable, len(args.PrivateSubnetCidrs))
	for i, cidr := range args.PrivateSubnetCidrs {
		s, err := ec2.NewSubnet(ctx, fmt.Sprintf("%s-private-subnet-%d", env, i), &ec2.SubnetArgs{
			VpcId:            v.ID(),
			CidrBlock:        pulumi.String(cidr),
			AvailabilityZone: pulumi.String(args.AvailabilityZones[i]),
			Tags:             tags.Name(fmt.Sprintf("%s-private-%s", env, args.AvailabilityZones[i])),
		}, opts...)
		if err != nil {
			return nil, err
		}
		privateSubnets[i] = s

		rt, err := ec2.NewRouteTable(ctx, fmt.Sprintf("%s-private-rt-%d", env, i), &ec2.RouteTableArgs{
			VpcId: v.ID(),
			Tags:  tags.Name(fmt.Sprintf("%s-private-rt-%d", env, i)),
		}, opts...)
		if err != nil {
			return nil, err
		}

		_, err = ec2.NewRoute(ctx, fmt.Sprintf("%s-private-nat-route-%d", env, i), &ec2.RouteArgs{
			RouteTableId:         rt.ID(),
			DestinationCidrBlock: pulumi.String("0.0.0.0/0"),
			NatGatewayId:         natGateways[i%len(natGateways)].ID(),
		}, opts...)
		if err != nil {
			return nil, err
		}

		_, err = ec2.NewRouteTableAssociation(ctx, fmt.Sprintf("%s-private-rta-%d", env, i), &ec2.RouteTableAssociationArgs{
			SubnetId:     s.ID(),
			RouteTableId: rt.ID(),
		}, opts...)
		if err != nil {
			return nil, err
		}

		privateRts[i] = rt
	}

	// Dedicated TGW subnets, one per AZ, with a route table that has no extra routes.
	tgwRt, err := ec2.NewRouteTable(ctx, fmt.Sprintf("%s-tgw-rt", env), &ec2.RouteTableArgs{
		VpcId: v.ID(),
		Tags:  tags.Name(fmt.Sprintf("%s-tgw-rt", env)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	tgwSubnets := make([]*ec2.Subnet, len(args.TgwSubnetCidrs))
	for i, cidr := range args.TgwSubnetCidrs {
		s, err := ec2.NewSubnet(ctx, fmt.Sprintf("%s-tgw-subnet-%d", env, i), &ec2.SubnetArgs{
			VpcId:            v.ID(),
			CidrBlock:        pulumi.String(cidr),
			AvailabilityZone: pulumi.String(args.AvailabilityZones[i]),
			Tags:             tags.Name(fmt.Sprintf("%s-tgw-%s", env, args.AvailabilityZones[i])),
		}, opts...)
		if err != nil {
			return nil, err
		}
		tgwSubnets[i] = s

		_, err = ec2.NewRouteTableAssociation(ctx, fmt.Sprintf("%s-tgw-rta-%d", env, i), &ec2.RouteTableAssociationArgs{
			SubnetId:     s.ID(),
			RouteTableId: tgwRt.ID(),
		}, opts...)
		if err != nil {
			return nil, err
		}
	}

	// VPC flow logs to CloudWatch.
	logGroup, err := cloudwatch.NewLogGroup(ctx, fmt.Sprintf("%s-vpc-flow-logs", env), &cloudwatch.LogGroupArgs{
		RetentionInDays: pulumi.Int(30),
		Tags:            tags.Name(fmt.Sprintf("%s-vpc-flow-logs", env)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	flowAssume, err := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []any{map[string]any{
			"Effect":    "Allow",
			"Principal": map[string]any{"Service": "vpc-flow-logs.amazonaws.com"},
			"Action":    "sts:AssumeRole",
		}},
	})
	if err != nil {
		return nil, err
	}

	flowRole, err := iam.NewRole(ctx, fmt.Sprintf("%s-flow-logs-role", env), &iam.RoleArgs{
		AssumeRolePolicy: pulumi.String(string(flowAssume)),
		Tags:             tags.Name(fmt.Sprintf("%s-flow-logs-role", env)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	_, err = iam.NewRolePolicy(ctx, fmt.Sprintf("%s-flow-logs-policy", env), &iam.RolePolicyArgs{
		Role: flowRole.Name,
		Policy: logGroup.Arn.ApplyT(func(arn string) (string, error) {
			b, err := json.Marshal(map[string]any{
				"Version": "2012-10-17",
				"Statement": []any{map[string]any{
					"Effect": "Allow",
					"Action": []string{
						"logs:CreateLogStream",
						"logs:PutLogEvents",
						"logs:DescribeLogGroups",
						"logs:DescribeLogStreams",
					},
					"Resource": []string{arn, arn + ":*"},
				}},
			})
			return string(b), err
		}).(pulumi.StringOutput),
	}, opts...)
	if err != nil {
		return nil, err
	}

	_, err = ec2.NewFlowLog(ctx, fmt.Sprintf("%s-flow-log", env), &ec2.FlowLogArgs{
		VpcId:              v.ID(),
		TrafficType:        pulumi.String("ALL"),
		LogDestinationType: pulumi.String("cloud-watch-logs"),
		LogDestination:     logGroup.Arn,
		IamRoleArn:         flowRole.Arn,
		Tags:               tags.Name(fmt.Sprintf("%s-flow-log", env)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	// Collect IDs
	var publicIds pulumi.StringArray
	for _, s := range publicSubnets {
		publicIds = append(publicIds, s.ID().ToStringOutput())
	}

	var privateIds pulumi.StringArray
	for _, s := range privateSubnets {
		privateIds = append(privateIds, s.ID().ToStringOutput())
	}

	var privateRtIds pulumi.StringArray
	for _, rt := range privateRts {
		privateRtIds = append(privateRtIds, rt.ID().ToStringOutput())
	}

	var tgwIds pulumi.StringArray
	for _, s := range tgwSubnets {
		tgwIds = append(tgwIds, s.ID().ToStringOutput())
	}

	return &Outputs{
		VpcId:                v.ID(),
		PublicSubnetIds:      publicIds,
		PrivateSubnetIds:     privateIds,
		PrivateRouteTableIds: privateRtIds,
		TgwSubnetIds:         tgwIds,
	}, nil
}
