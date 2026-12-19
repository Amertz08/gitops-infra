package vpn

import (
	"fmt"
	"strings"

	"github.com/adammertz/gitops-infra/pulumi/networking/pkg/tags"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2clientvpn"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

type Args struct {
	Env              string
	VpcId            pulumi.StringInput
	PrivateSubnetIds pulumi.StringArray
	ServerCertArn    pulumi.StringInput
	ClientCaArn      pulumi.StringInput
	ClientCidr       string // CIDR assigned to VPN clients, e.g. "172.16.0.0/22"
	// AuthorizedCidrs are the networks VPN clients may reach, e.g. the ops VPC and each spoke.
	AuthorizedCidrs []string
	// SpokeVpcCidrs are added as VPN routes so clients can reach spoke VPCs via TGW.
	SpokeVpcCidrs []string
	// DnsServers are pushed to clients, e.g. the VPC resolver so private endpoint names resolve.
	DnsServers []string
}

type Outputs struct {
	EndpointId pulumi.IDOutput
	DnsName    pulumi.StringOutput
}

func New(ctx *pulumi.Context, args Args, opts ...pulumi.ResourceOption) (*Outputs, error) {
	env := args.Env

	sg, err := ec2.NewSecurityGroup(ctx, fmt.Sprintf("%s-vpn-sg", env), &ec2.SecurityGroupArgs{
		VpcId:       args.VpcId,
		Description: pulumi.String("Client VPN endpoint"),
		Egress: ec2.SecurityGroupEgressArray{
			&ec2.SecurityGroupEgressArgs{
				Protocol:   pulumi.String("-1"),
				FromPort:   pulumi.Int(0),
				ToPort:     pulumi.Int(0),
				CidrBlocks: pulumi.StringArray{pulumi.String("0.0.0.0/0")},
			},
		},
		Tags: tags.Name(fmt.Sprintf("%s-vpn-sg", env)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	logGroup, err := cloudwatch.NewLogGroup(ctx, fmt.Sprintf("%s-vpn-logs", env), &cloudwatch.LogGroupArgs{
		RetentionInDays: pulumi.Int(90),
		Tags:            tags.Name(fmt.Sprintf("%s-vpn-logs", env)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	logStream, err := cloudwatch.NewLogStream(ctx, fmt.Sprintf("%s-vpn-connections", env), &cloudwatch.LogStreamArgs{
		LogGroupName: logGroup.Name,
	}, opts...)
	if err != nil {
		return nil, err
	}

	endpoint, err := ec2clientvpn.NewEndpoint(ctx, fmt.Sprintf("%s-vpn-endpoint", env), &ec2clientvpn.EndpointArgs{
		ServerCertificateArn: args.ServerCertArn,
		ClientCidrBlock:      pulumi.String(args.ClientCidr),
		SplitTunnel:          pulumi.Bool(true),
		SecurityGroupIds:     pulumi.StringArray{sg.ID().ToStringOutput()},
		VpcId:                args.VpcId,
		DnsServers:           pulumi.ToStringArray(args.DnsServers),
		AuthenticationOptions: ec2clientvpn.EndpointAuthenticationOptionArray{
			&ec2clientvpn.EndpointAuthenticationOptionArgs{
				Type:                    pulumi.String("certificate-authentication"),
				RootCertificateChainArn: args.ClientCaArn,
			},
		},
		ConnectionLogOptions: &ec2clientvpn.EndpointConnectionLogOptionsArgs{
			Enabled:             pulumi.Bool(true),
			CloudwatchLogGroup:  logGroup.Name,
			CloudwatchLogStream: logStream.Name,
		},
		Tags: tags.Name(fmt.Sprintf("%s-vpn-endpoint", env)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	// One association per private subnet for AZ redundancy. Index 0 keeps its original name so
	// the existing association is adopted rather than replaced.
	subnetIds := args.PrivateSubnetIds.ToStringArrayOutput()
	var assocs []pulumi.Resource
	for j := range len(args.PrivateSubnetIds) {
		var assocAliases []pulumi.ResourceOption
		if j == 0 {
			assocAliases = append(assocAliases, pulumi.Aliases([]pulumi.Alias{{Name: pulumi.String(fmt.Sprintf("%s-vpn-assoc", env))}}))
		}
		assoc, err := ec2clientvpn.NewNetworkAssociation(ctx, fmt.Sprintf("%s-vpn-assoc-%d", env, j), &ec2clientvpn.NetworkAssociationArgs{
			ClientVpnEndpointId: endpoint.ID(),
			SubnetId:            subnetIds.Index(pulumi.Int(j)),
		}, append(append(opts, pulumi.DependsOn([]pulumi.Resource{endpoint})), assocAliases...)...)
		if err != nil {
			return nil, err
		}
		assocs = append(assocs, assoc)
	}

	assocOpts := append(opts, pulumi.DependsOn(assocs))

	for i, cidr := range args.AuthorizedCidrs {
		_, err = ec2clientvpn.NewAuthorizationRule(ctx, fmt.Sprintf("%s-vpn-auth-%d", env, i), &ec2clientvpn.AuthorizationRuleArgs{
			ClientVpnEndpointId: endpoint.ID(),
			TargetNetworkCidr:   pulumi.String(cidr),
			AuthorizeAllGroups:  pulumi.Bool(true),
		}, assocOpts...)
		if err != nil {
			return nil, err
		}
	}

	for i, cidr := range args.SpokeVpcCidrs {
		for j := range len(args.PrivateSubnetIds) {
			var routeAliases []pulumi.ResourceOption
			if j == 0 {
				routeAliases = append(routeAliases, pulumi.Aliases([]pulumi.Alias{{Name: pulumi.String(fmt.Sprintf("%s-vpn-route-%d", env, i))}}))
			}
			_, err = ec2clientvpn.NewRoute(ctx, fmt.Sprintf("%s-vpn-route-%d-%d", env, i, j), &ec2clientvpn.RouteArgs{
				ClientVpnEndpointId:  endpoint.ID(),
				DestinationCidrBlock: pulumi.String(cidr),
				TargetVpcSubnetId:    subnetIds.Index(pulumi.Int(j)),
			}, append(append(assocOpts, pulumi.DependsOn(assocs)), routeAliases...)...)
			if err != nil {
				return nil, err
			}
		}
	}

	return &Outputs{EndpointId: endpoint.ID(), DnsName: endpoint.DnsName}, nil
}

// ClientConfig renders an OpenVPN profile for the endpoint with the client cert embedded.
func ClientConfig(dnsName, caPem, certPem, keyPem pulumi.StringOutput) pulumi.StringOutput {
	return pulumi.All(dnsName, caPem, certPem, keyPem).ApplyT(func(vals []any) string {
		return renderClientConfig(vals[0].(string), vals[1].(string), vals[2].(string), vals[3].(string))
	}).(pulumi.StringOutput)
}

func renderClientConfig(dnsName, caPem, certPem, keyPem string) string {
	lines := []string{
		"client",
		"dev tun",
		"proto udp",
		fmt.Sprintf("remote %s 443", strings.TrimPrefix(dnsName, "*.")),
		"remote-random-hostname",
		"resolv-retry infinite",
		"nobind",
		"remote-cert-tls server",
		"cipher AES-256-GCM",
		"verb 3",
		"reneg-sec 0",
		"<ca>",
		strings.TrimSpace(caPem),
		"</ca>",
		"<cert>",
		strings.TrimSpace(certPem),
		"</cert>",
		"<key>",
		strings.TrimSpace(keyPem),
		"</key>",
	}
	return strings.Join(lines, "\n") + "\n"
}
