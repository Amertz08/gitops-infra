// Package grafanadb creates Grafana's shared PostgreSQL database (RDS Multi-AZ) and publishes its host
// and password to SSM under /<cluster>/grafana/ for External Secrets; it lives in this project so
// dashboards and users survive cluster destroy/recreate.
package grafanadb

import (
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/ops-cluster-observability/pkg/tags"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/rds"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ssm"
	awsvpc "github.com/pulumi/pulumi-aws/sdk/v7/go/aws/vpc"
	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

type Args struct {
	Name             string // "ops"; the cluster is "<Name>-cluster"
	VpcId, VpcCidr   pulumi.StringInput
	PrivateSubnetIds pulumi.StringArrayInput
}

type Outputs struct{ Address pulumi.StringOutput }

func New(ctx *pulumi.Context, args Args, opts ...pulumi.ResourceOption) (*Outputs, error) {
	n := args.Name + "-grafana-db"
	clusterName := args.Name + "-cluster"

	// Special characters are off because RDS rejects '/', '@', '"' and spaces.
	password, err := random.NewRandomPassword(ctx, n+"-password", &random.RandomPasswordArgs{
		Length:  pulumi.Int(32),
		Special: pulumi.Bool(false),
	}, opts...)
	if err != nil {
		return nil, err
	}

	subnetGroup, err := rds.NewSubnetGroup(ctx, n, &rds.SubnetGroupArgs{
		Name:      pulumi.String(n),
		SubnetIds: args.PrivateSubnetIds,
		Tags:      tags.Name(n),
	}, opts...)
	if err != nil {
		return nil, err
	}

	sg, err := ec2.NewSecurityGroup(ctx, n+"-sg", &ec2.SecurityGroupArgs{
		VpcId:       args.VpcId,
		Description: pulumi.String(fmt.Sprintf("%s Grafana database", args.Name)),
		Tags:        tags.Name(n + "-sg"),
	}, opts...)
	if err != nil {
		return nil, err
	}

	// The VPC CIDR is used instead of the cluster security group, which belongs to the later ops-cluster stack.
	_, err = awsvpc.NewSecurityGroupIngressRule(ctx, n+"-in-5432", &awsvpc.SecurityGroupIngressRuleArgs{
		SecurityGroupId: sg.ID(),
		CidrIpv4:        args.VpcCidr,
		IpProtocol:      pulumi.String("tcp"),
		FromPort:        pulumi.Int(5432),
		ToPort:          pulumi.Int(5432),
		Description:     pulumi.String("PostgreSQL from the ops VPC"),
		Tags:            tags.Name(n + "-in-5432"),
	}, opts...)
	if err != nil {
		return nil, err
	}

	instance, err := rds.NewInstance(ctx, n, &rds.InstanceArgs{
		Identifier:              pulumi.String(n),
		Engine:                  pulumi.String("postgres"),
		EngineVersion:           pulumi.String("18"),
		InstanceClass:           pulumi.String("db.t4g.micro"),
		AllocatedStorage:        pulumi.Int(20),
		StorageType:             pulumi.String("gp3"),
		StorageEncrypted:        pulumi.Bool(true),
		MultiAz:                 pulumi.Bool(true),
		DbName:                  pulumi.String("grafana"),
		Username:                pulumi.String("grafana"),
		Password:                password.Result,
		DbSubnetGroupName:       subnetGroup.Name,
		VpcSecurityGroupIds:     pulumi.StringArray{sg.ID()},
		PubliclyAccessible:      pulumi.Bool(false),
		BackupRetentionPeriod:   pulumi.Int(7),
		AutoMinorVersionUpgrade: pulumi.Bool(true),
		DeletionProtection:      pulumi.Bool(true),
		SkipFinalSnapshot:       pulumi.Bool(false),
		FinalSnapshotIdentifier: pulumi.String(n + "-final"),
		Tags:                    tags.Name(n),
	}, opts...)
	if err != nil {
		return nil, err
	}

	_, err = ssm.NewParameter(ctx, n+"-host-param", &ssm.ParameterArgs{
		Name:          pulumi.Sprintf("/%s/grafana/db-host", clusterName),
		Type:          pulumi.String("String"),
		InsecureValue: instance.Address,
		Description:   pulumi.String("Grafana PostgreSQL host"),
		Tags:          tags.Name(n + "-host-param"),
	}, opts...)
	if err != nil {
		return nil, err
	}
	_, err = ssm.NewParameter(ctx, n+"-password-param", &ssm.ParameterArgs{
		Name:        pulumi.Sprintf("/%s/grafana/db-password", clusterName),
		Type:        pulumi.String("SecureString"),
		Value:       password.Result,
		Description: pulumi.String("Grafana PostgreSQL password"),
		Tags:        tags.Name(n + "-password-param"),
	}, opts...)
	if err != nil {
		return nil, err
	}

	return &Outputs{Address: instance.Address}, nil
}
