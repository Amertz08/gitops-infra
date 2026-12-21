// Package ingress creates the internet-facing and internal NLBs that pass TCP 80/443 through to
// Envoy Gateway. Each NLB fronts one Gateway, whose Envoy Service is a NodePort Service with fixed
// node ports; the target groups are instance targets on those ports, and the managed node group's
// Auto Scaling group registers every node in them. The internal NLB is also published as `*.<zone>`
// and `apps.nlb.<zone>` in the dns project's private zone, and the public NLB as `apps.nlb.<zone>`
// in its public zone.
package ingress

import (
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/ops-cluster/pkg/tags"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/autoscaling"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/lb"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/route53"
	awsvpc "github.com/pulumi/pulumi-aws/sdk/v7/go/aws/vpc"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// Node ports of the Envoy Gateway Services. They must equal the nodePort values in
// ops-cluster/envoy-gateway/gateways/public.yaml (public NLB) and private.yaml (internal NLB).
const (
	PublicHttpNodePort    = 30080
	PublicHttpsNodePort   = 30443
	InternalHttpNodePort  = 31080
	InternalHttpsNodePort = 31443
)

type Args struct {
	// Name is the cluster name and the prefix for every resource created here.
	Name                   string
	VpcId                  pulumi.StringInput
	PublicSubnetIds        pulumi.StringArrayInput
	PrivateSubnetIds       pulumi.StringArrayInput
	ClusterSecurityGroupId pulumi.StringInput
	// NodeAsgName is the managed node group's Auto Scaling group; it is attached to every target group.
	NodeAsgName pulumi.StringInput
	// InternalAllowedCidrs may reach the internal NLB on 80/443.
	InternalAllowedCidrs pulumi.StringArray
	// InternalZoneId and InternalZoneName identify the ops.internal private zone owned by the dns project.
	InternalZoneId   pulumi.StringInput
	InternalZoneName pulumi.StringInput
	// PublicZoneId and PublicZoneName identify the ops.adammertz.com public zone owned by the dns project.
	PublicZoneId   pulumi.StringInput
	PublicZoneName pulumi.StringInput
}

type Outputs struct {
	PublicNlbDnsName   pulumi.StringOutput
	InternalNlbDnsName pulumi.StringOutput
}

func New(ctx *pulumi.Context, args Args, opts ...pulumi.ResourceOption) (*Outputs, error) {
	pub, err := newNlb(ctx, args, "pub", false, args.PublicSubnetIds, pulumi.StringArray{pulumi.String("0.0.0.0/0")}, PublicHttpNodePort, PublicHttpsNodePort, opts...)
	if err != nil {
		return nil, err
	}
	internal, err := newNlb(ctx, args, "int", true, args.PrivateSubnetIds, args.InternalAllowedCidrs, InternalHttpNodePort, InternalHttpsNodePort, opts...)
	if err != nil {
		return nil, err
	}

	_, err = route53.NewRecord(ctx, fmt.Sprintf("%s-internal-wildcard", args.Name), &route53.RecordArgs{
		ZoneId: args.InternalZoneId,
		Name:   pulumi.Sprintf("*.%s", args.InternalZoneName),
		Type:   pulumi.String("A"),
		Aliases: route53.RecordAliasArray{
			&route53.RecordAliasArgs{
				Name:                 internal.DnsName,
				ZoneId:               internal.ZoneId,
				EvaluateTargetHealth: pulumi.Bool(false),
			},
		},
	}, opts...)
	if err != nil {
		return nil, err
	}

	if err := nlbAliasRecord(ctx, args.Name+"-public-nlb-record", args.PublicZoneId, pulumi.Sprintf("apps.nlb.%s", args.PublicZoneName), pub.DnsName, pub.ZoneId, opts...); err != nil {
		return nil, err
	}
	if err := nlbAliasRecord(ctx, args.Name+"-internal-nlb-record", args.InternalZoneId, pulumi.Sprintf("apps.nlb.%s", args.InternalZoneName), internal.DnsName, internal.ZoneId, opts...); err != nil {
		return nil, err
	}

	return &Outputs{
		PublicNlbDnsName:   pub.DnsName,
		InternalNlbDnsName: internal.DnsName,
	}, nil
}

// nlbAliasRecord creates an A alias record at recordName in the zone, pointing at an NLB.
func nlbAliasRecord(ctx *pulumi.Context, name string, zoneId, recordName pulumi.StringInput, dnsName, lbZoneId pulumi.StringOutput, opts ...pulumi.ResourceOption) error {
	_, err := route53.NewRecord(ctx, name, &route53.RecordArgs{
		ZoneId: zoneId,
		Name:   recordName,
		Type:   pulumi.String("A"),
		Aliases: route53.RecordAliasArray{
			&route53.RecordAliasArgs{
				Name:                 dnsName,
				ZoneId:               lbZoneId,
				EvaluateTargetHealth: pulumi.Bool(false),
			},
		},
	}, opts...)
	return err
}

// newNlb creates one NLB with TCP 80/443 listeners forwarding to instance target groups on the
// Envoy NodePorts, attached to the node Auto Scaling group. Logical names stay short: AWS caps
// NLB and target group names at 32 characters, including Pulumi's 8-character autoname suffix.
func newNlb(ctx *pulumi.Context, args Args, scheme string, internal bool, subnets pulumi.StringArrayInput, ingressCidrs pulumi.StringArray, httpNodePort, httpsNodePort int, opts ...pulumi.ResourceOption) (*lb.LoadBalancer, error) {
	prefix := fmt.Sprintf("%s-%s", args.Name, scheme)

	sg, err := ec2.NewSecurityGroup(ctx, prefix+"-nlb-sg", &ec2.SecurityGroupArgs{
		VpcId:       args.VpcId,
		Description: pulumi.String(fmt.Sprintf("%s %s NLB", args.Name, scheme)),
		Tags:        tags.Name(prefix + "-nlb-sg"),
	}, opts...)
	if err != nil {
		return nil, err
	}

	for i, cidr := range ingressCidrs {
		for _, port := range []int{80, 443} {
			name := fmt.Sprintf("%s-nlb-in-%d-%d", prefix, i, port)
			_, err = awsvpc.NewSecurityGroupIngressRule(ctx, name, &awsvpc.SecurityGroupIngressRuleArgs{
				SecurityGroupId: sg.ID(),
				CidrIpv4:        cidr.ToStringOutput(),
				IpProtocol:      pulumi.String("tcp"),
				FromPort:        pulumi.Int(port),
				ToPort:          pulumi.Int(port),
				Tags:            tags.Name(name),
			}, opts...)
			if err != nil {
				return nil, err
			}
		}
	}

	for _, port := range []int{httpNodePort, httpsNodePort} {
		outName := fmt.Sprintf("%s-nlb-out-%d", prefix, port)
		_, err = awsvpc.NewSecurityGroupEgressRule(ctx, outName, &awsvpc.SecurityGroupEgressRuleArgs{
			SecurityGroupId:           sg.ID(),
			ReferencedSecurityGroupId: args.ClusterSecurityGroupId,
			IpProtocol:                pulumi.String("tcp"),
			FromPort:                  pulumi.Int(port),
			ToPort:                    pulumi.Int(port),
			Tags:                      tags.Name(outName),
		}, opts...)
		if err != nil {
			return nil, err
		}

		inName := fmt.Sprintf("%s-nlb-to-nodes-%d", prefix, port)
		_, err = awsvpc.NewSecurityGroupIngressRule(ctx, inName, &awsvpc.SecurityGroupIngressRuleArgs{
			SecurityGroupId:           args.ClusterSecurityGroupId,
			ReferencedSecurityGroupId: sg.ID(),
			IpProtocol:                pulumi.String("tcp"),
			FromPort:                  pulumi.Int(port),
			ToPort:                    pulumi.Int(port),
			Description:               pulumi.String(fmt.Sprintf("%s NLB to Envoy NodePort", scheme)),
			Tags:                      tags.Name(inName),
		}, opts...)
		if err != nil {
			return nil, err
		}
	}

	lbRes, err := lb.NewLoadBalancer(ctx, prefix+"-nlb", &lb.LoadBalancerArgs{
		LoadBalancerType:             pulumi.String("network"),
		Internal:                     pulumi.Bool(internal),
		Subnets:                      subnets,
		SecurityGroups:               pulumi.StringArray{sg.ID()},
		EnableCrossZoneLoadBalancing: pulumi.Bool(true),
		Tags:                         tags.Name(prefix + "-nlb"),
	}, opts...)
	if err != nil {
		return nil, err
	}

	for _, l := range []struct {
		suffix   string
		port     int
		nodePort int
	}{
		{"http", 80, httpNodePort},
		{"https", 443, httpsNodePort},
	} {
		tgName := fmt.Sprintf("%s-%s", prefix, l.suffix)
		tg, err := lb.NewTargetGroup(ctx, tgName, &lb.TargetGroupArgs{
			Port:       pulumi.Int(l.nodePort),
			Protocol:   pulumi.String("TCP"),
			TargetType: pulumi.String("instance"),
			VpcId:      args.VpcId,
			// The node SG rules reference the NLB SG, which only matches when the NLB is the source.
			PreserveClientIp: pulumi.String("false"),
			HealthCheck: &lb.TargetGroupHealthCheckArgs{
				Protocol: pulumi.String("TCP"),
				Port:     pulumi.String("traffic-port"),
			},
			Tags: tags.Name(tgName),
		}, opts...)
		if err != nil {
			return nil, err
		}

		listenerName := fmt.Sprintf("%s-%d", prefix, l.port)
		_, err = lb.NewListener(ctx, listenerName, &lb.ListenerArgs{
			LoadBalancerArn: lbRes.Arn,
			Port:            pulumi.Int(l.port),
			Protocol:        pulumi.String("TCP"),
			DefaultActions: lb.ListenerDefaultActionArray{
				&lb.ListenerDefaultActionArgs{
					Type:           pulumi.String("forward"),
					TargetGroupArn: tg.Arn,
				},
			},
			Tags: tags.Name(listenerName),
		}, opts...)
		if err != nil {
			return nil, err
		}

		_, err = autoscaling.NewAttachment(ctx, tgName+"-asg", &autoscaling.AttachmentArgs{
			AutoscalingGroupName: args.NodeAsgName,
			LbTargetGroupArn:     tg.Arn,
		}, opts...)
		if err != nil {
			return nil, err
		}
	}

	return lbRes, nil
}
