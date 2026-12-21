// Package ingress creates the per-cluster internet-facing and internal NLBs that
// pass TCP 80/443 through to Envoy, plus the policy that lets the AWS Load Balancer
// Controller bind Envoy pods to the target groups (TargetGroupBinding). The controller
// role itself lives in the cluster IAM projects, so it survives cluster destroy.
// It also publishes each NLB as `apps.nlb.<zone>` in the dns project's public and private zones.
package ingress

import (
	"encoding/json"
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/app-cluster/pkg/tags"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	awseks "github.com/pulumi/pulumi-aws/sdk/v7/go/aws/eks"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/lb"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/route53"
	awsvpc "github.com/pulumi/pulumi-aws/sdk/v7/go/aws/vpc"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// Envoy Gateway runs listeners 80/443 on container ports 10080/10443 (privileged port + 10000).
const (
	HttpTargetPort  = 10080
	HttpsTargetPort = 10443
)

type Args struct {
	// Name is the cluster name and the prefix for every resource created here.
	Name                   string
	VpcId                  pulumi.StringInput
	PublicSubnetIds        pulumi.StringArrayInput
	PrivateSubnetIds       pulumi.StringArrayInput
	ClusterName            pulumi.StringInput
	ClusterSecurityGroupId pulumi.StringInput
	// InternalAllowedCidrs may reach the internal NLB on 80/443.
	InternalAllowedCidrs pulumi.StringArray
	// LbControllerRoleArn and LbControllerRoleName identify the controller role owned by the cluster IAM projects.
	LbControllerRoleArn  pulumi.StringInput
	LbControllerRoleName pulumi.StringInput
	// InternalZoneId/InternalZoneName and PublicZoneId/PublicZoneName identify the <env>.internal private and <env>.adammertz.com public zones owned by the dns project.
	InternalZoneId   pulumi.StringInput
	InternalZoneName pulumi.StringInput
	PublicZoneId     pulumi.StringInput
	PublicZoneName   pulumi.StringInput
}

type Outputs struct {
	PublicNlbDnsName            pulumi.StringOutput
	InternalNlbDnsName          pulumi.StringOutput
	PublicHttpTargetGroupArn    pulumi.StringOutput
	PublicHttpsTargetGroupArn   pulumi.StringOutput
	InternalHttpTargetGroupArn  pulumi.StringOutput
	InternalHttpsTargetGroupArn pulumi.StringOutput
}

type nlb struct {
	dnsName          pulumi.StringOutput
	zoneId           pulumi.StringOutput
	httpTargetGroup  pulumi.StringOutput
	httpsTargetGroup pulumi.StringOutput
}

func New(ctx *pulumi.Context, args Args, opts ...pulumi.ResourceOption) (*Outputs, error) {
	pub, err := newNlb(ctx, args, "pub", false, args.PublicSubnetIds, pulumi.StringArray{pulumi.String("0.0.0.0/0")}, opts...)
	if err != nil {
		return nil, err
	}
	internal, err := newNlb(ctx, args, "int", true, args.PrivateSubnetIds, args.InternalAllowedCidrs, opts...)
	if err != nil {
		return nil, err
	}

	n := args.Name

	if err := nlbAliasRecord(ctx, n+"-public-nlb-record", args.PublicZoneId, pulumi.Sprintf("apps.nlb.%s", args.PublicZoneName), pub.dnsName, pub.zoneId, opts...); err != nil {
		return nil, err
	}
	if err := nlbAliasRecord(ctx, n+"-internal-nlb-record", args.InternalZoneId, pulumi.Sprintf("apps.nlb.%s", args.InternalZoneName), internal.dnsName, internal.zoneId, opts...); err != nil {
		return nil, err
	}

	// Pulumi owns the NLBs, so the controller only describes and (de)registers targets.
	_, err = iam.NewRolePolicy(ctx, fmt.Sprintf("%s-lbc-policy", n), &iam.RolePolicyArgs{
		Role: args.LbControllerRoleName,
		Policy: pulumi.All(pub.httpTargetGroup, pub.httpsTargetGroup, internal.httpTargetGroup, internal.httpsTargetGroup).
			ApplyT(func(arns []any) (string, error) {
				tgs := make([]string, len(arns))
				for i, a := range arns {
					tgs[i] = a.(string)
				}
				b, err := json.Marshal(map[string]any{
					"Version": "2012-10-17",
					"Statement": []any{
						map[string]any{
							"Effect": "Allow",
							"Action": []string{
								"elasticloadbalancing:DescribeLoadBalancers",
								"elasticloadbalancing:DescribeTargetGroups",
								"elasticloadbalancing:DescribeTargetHealth",
								"elasticloadbalancing:DescribeListeners",
								"elasticloadbalancing:DescribeTags",
								"elasticloadbalancing:DescribeTargetGroupAttributes",
								"elasticloadbalancing:DescribeLoadBalancerAttributes",
								"ec2:DescribeInstances",
								"ec2:DescribeNetworkInterfaces",
								"ec2:DescribeSecurityGroups",
								"ec2:DescribeSubnets",
								"ec2:DescribeVpcs",
								"ec2:DescribeAvailabilityZones",
								"ec2:DescribeTags",
							},
							"Resource": "*",
						},
						map[string]any{
							"Effect": "Allow",
							"Action": []string{
								"elasticloadbalancing:RegisterTargets",
								"elasticloadbalancing:DeregisterTargets",
							},
							"Resource": tgs,
						},
					},
				})
				return string(b), err
			}).(pulumi.StringOutput),
	}, opts...)
	if err != nil {
		return nil, err
	}

	_, err = awseks.NewPodIdentityAssociation(ctx, fmt.Sprintf("%s-lbc-pod-identity", n), &awseks.PodIdentityAssociationArgs{
		ClusterName:    args.ClusterName,
		Namespace:      pulumi.String("kube-system"),
		ServiceAccount: pulumi.String("aws-load-balancer-controller"),
		RoleArn:        args.LbControllerRoleArn,
		Tags:           tags.Name(fmt.Sprintf("%s-lbc-pod-identity", n)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	return &Outputs{
		PublicNlbDnsName:            pub.dnsName,
		InternalNlbDnsName:          internal.dnsName,
		PublicHttpTargetGroupArn:    pub.httpTargetGroup,
		PublicHttpsTargetGroupArn:   pub.httpsTargetGroup,
		InternalHttpTargetGroupArn:  internal.httpTargetGroup,
		InternalHttpsTargetGroupArn: internal.httpsTargetGroup,
	}, nil
}

// nlbAliasRecord publishes an NLB as an alias A record in a Route53 zone.
func nlbAliasRecord(ctx *pulumi.Context, name string, zoneId, recordName pulumi.StringInput, dnsName, lbZoneId pulumi.StringOutput, opts ...pulumi.ResourceOption) error {
	_, err := route53.NewRecord(ctx, name, &route53.RecordArgs{
		ZoneId: zoneId,
		Name:   recordName,
		Type:   pulumi.String("A"),
		Aliases: route53.RecordAliasArray{&route53.RecordAliasArgs{
			Name:                 dnsName,
			ZoneId:               lbZoneId,
			EvaluateTargetHealth: pulumi.Bool(false),
		}},
	}, opts...)
	return err
}

// newNlb creates one NLB with TCP 80/443 listeners forwarding to IP target groups on the
// Envoy ports. Logical names stay short: AWS caps NLB and target group names at 32
// characters, including Pulumi's 8-character autoname suffix.
func newNlb(ctx *pulumi.Context, args Args, scheme string, internal bool, subnets pulumi.StringArrayInput, ingressCidrs pulumi.StringArray, opts ...pulumi.ResourceOption) (*nlb, error) {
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

	for _, tport := range []int{HttpTargetPort, HttpsTargetPort} {
		outName := fmt.Sprintf("%s-nlb-out-%d", prefix, tport)
		_, err = awsvpc.NewSecurityGroupEgressRule(ctx, outName, &awsvpc.SecurityGroupEgressRuleArgs{
			SecurityGroupId:           sg.ID(),
			ReferencedSecurityGroupId: args.ClusterSecurityGroupId,
			IpProtocol:                pulumi.String("tcp"),
			FromPort:                  pulumi.Int(tport),
			ToPort:                    pulumi.Int(tport),
			Tags:                      tags.Name(outName),
		}, opts...)
		if err != nil {
			return nil, err
		}

		inName := fmt.Sprintf("%s-nlb-to-pods-%d", prefix, tport)
		_, err = awsvpc.NewSecurityGroupIngressRule(ctx, inName, &awsvpc.SecurityGroupIngressRuleArgs{
			SecurityGroupId:           args.ClusterSecurityGroupId,
			ReferencedSecurityGroupId: sg.ID(),
			IpProtocol:                pulumi.String("tcp"),
			FromPort:                  pulumi.Int(tport),
			ToPort:                    pulumi.Int(tport),
			Description:               pulumi.String(fmt.Sprintf("%s NLB to Envoy", scheme)),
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

	out := &nlb{dnsName: lbRes.DnsName, zoneId: lbRes.ZoneId}
	for _, l := range []struct {
		suffix     string
		port       int
		targetPort int
		arn        *pulumi.StringOutput
	}{
		{"http", 80, HttpTargetPort, &out.httpTargetGroup},
		{"https", 443, HttpsTargetPort, &out.httpsTargetGroup},
	} {
		tgName := fmt.Sprintf("%s-%s", prefix, l.suffix)
		tg, err := lb.NewTargetGroup(ctx, tgName, &lb.TargetGroupArgs{
			Port:       pulumi.Int(l.targetPort),
			Protocol:   pulumi.String("TCP"),
			TargetType: pulumi.String("ip"),
			VpcId:      args.VpcId,
			// The pod SG rules reference the NLB SG, which only matches when the NLB is the source.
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
		*l.arn = tg.Arn
	}

	return out, nil
}
