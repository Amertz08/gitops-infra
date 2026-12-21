package main

import (
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/dns/pkg/tags"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/route53"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/config"
)

func main() { pulumi.Run(program) }

const publicApex = "adammertz.com"

func program(ctx *pulumi.Context) error {
	env := ctx.Stack()
	switch env {
	case "ops", "qa", "prod":
	default:
		return fmt.Errorf("unknown stack: %s", env)
	}
	cfg := config.New(ctx, "dns")

	netRef, err := pulumi.NewStackReference(ctx, "networking-stack", &pulumi.StackReferenceArgs{
		Name: pulumi.String(cfg.Require("networkingStackRef")),
	})
	if err != nil {
		return err
	}
	vpcs := route53.ZoneVpcArray{&route53.ZoneVpcArgs{VpcId: stringOutput(netRef, "vpcId")}}

	// VPN clients resolve through the ops VPC resolver, so spoke zones must also be associated with the ops VPC.
	if env != "ops" {
		opsRef, err := pulumi.NewStackReference(ctx, "ops-networking-stack", &pulumi.StackReferenceArgs{
			Name: pulumi.String(cfg.Require("opsNetworkingStackRef")),
		})
		if err != nil {
			return err
		}
		vpcs = append(vpcs, &route53.ZoneVpcArgs{VpcId: stringOutput(opsRef, "vpcId")})
	}

	// ops.internal must match the dnsNames in ops-cluster/envoy-gateway/gateways/certificate.yaml.
	zoneName := env + ".internal"
	zone, err := route53.NewZone(ctx, env+"-internal-zone", &route53.ZoneArgs{
		Name:    pulumi.String(zoneName),
		Vpcs:    vpcs,
		Comment: pulumi.String(fmt.Sprintf("Private names for the %s environment; records are owned by the stacks that own their targets", env)),
		Tags:    tags.Name(env + "-internal-zone"),
	})
	if err != nil {
		return err
	}

	ctx.Export("internalZoneId", zone.ZoneId)
	ctx.Export("internalZoneName", zone.Name)

	// Public zone: no Vpcs, so Route53 treats it as public. Delegate from the apex with NS records set to publicZoneNameServers.
	publicZone, err := route53.NewZone(ctx, env+"-public-zone", &route53.ZoneArgs{
		Name:    pulumi.String(env + "." + publicApex),
		Comment: pulumi.String(fmt.Sprintf("Public names for the %s environment; delegate from %s with NS records set to publicZoneNameServers", env, publicApex)),
		Tags:    tags.Name(env + "-public-zone"),
	})
	if err != nil {
		return err
	}
	ctx.Export("publicZoneId", publicZone.ZoneId)
	ctx.Export("publicZoneName", publicZone.Name)
	ctx.Export("publicZoneNameServers", publicZone.NameServers)
	return nil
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
