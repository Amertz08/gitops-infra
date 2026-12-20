package eks

import (
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/app-cluster/pkg/tags"
	awseks "github.com/pulumi/pulumi-aws/sdk/v7/go/aws/eks"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ssm"
	awsvpc "github.com/pulumi/pulumi-aws/sdk/v7/go/aws/vpc"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

type Args struct {
	// Name prefixes every resource created here; the EKS cluster itself is named "<Name>-cluster".
	Name             string
	VpcId            pulumi.StringInput
	PrivateSubnetIds pulumi.StringArrayInput
	InstanceType     string
	NodeCount        int
	// ApiAllowedCidrs may reach the private API endpoint on 443 (VPN clients arrive SNATed from the ops VPC).
	ApiAllowedCidrs pulumi.StringArray
	// ArgoCdRoleArn is the ops Argo CD capability role (from ops-cluster-iam), granted cluster-admin here.
	ArgoCdRoleArn pulumi.StringInput
	// ClusterRoleArn and NodeRoleArn are owned by the app-cluster-iam project so they survive cluster destroy.
	ClusterRoleArn pulumi.StringInput
	NodeRoleArn    pulumi.StringInput
	// ExternalSecretsRoleArn is this cluster's External Secrets role (from the app-cluster-iam project), bound to external-secrets/external-secrets via Pod Identity.
	ExternalSecretsRoleArn pulumi.StringInput
}

type Outputs struct {
	ClusterName                 pulumi.StringOutput
	ClusterArn                  pulumi.StringOutput
	ClusterEndpoint             pulumi.StringOutput
	ClusterCertificateAuthority pulumi.StringOutput
	OidcProviderArn             pulumi.StringOutput
	// ClusterSecurityGroupId is the EKS-managed security group on the control plane ENIs, nodes and pods.
	ClusterSecurityGroupId pulumi.StringOutput
	// Kubeconfig uses aws eks get-token for authentication (no static credentials).
	Kubeconfig pulumi.StringOutput
}

const clusterAdminPolicyArn = "arn:aws:eks::aws:cluster-access-policy/AmazonEKSClusterAdminPolicy"

func New(ctx *pulumi.Context, args Args, opts ...pulumi.ResourceOption) (*Outputs, error) {
	name := args.Name
	eksName := fmt.Sprintf("%s-cluster", name)

	// EKS cluster
	cluster, err := awseks.NewCluster(ctx, eksName, &awseks.ClusterArgs{
		Name:    pulumi.String(eksName),
		RoleArn: args.ClusterRoleArn,
		VpcConfig: &awseks.ClusterVpcConfigArgs{
			SubnetIds:             args.PrivateSubnetIds,
			EndpointPrivateAccess: pulumi.Bool(true),
			EndpointPublicAccess:  pulumi.Bool(false),
		},
		AccessConfig: &awseks.ClusterAccessConfigArgs{
			AuthenticationMode:                      pulumi.String("API_AND_CONFIG_MAP"),
			BootstrapClusterCreatorAdminPermissions: pulumi.Bool(true),
		},
		Tags: roleTags(eksName),
	}, opts...)
	if err != nil {
		return nil, err
	}

	// The cluster ARN is published to SSM for consumers outside Pulumi.
	paramName := fmt.Sprintf("%s-arn-param", name)
	_, err = ssm.NewParameter(ctx, paramName, &ssm.ParameterArgs{
		Name:          pulumi.String(fmt.Sprintf("/%s/arn", eksName)),
		Description:   pulumi.String(fmt.Sprintf("ARN of the %s EKS cluster", eksName)),
		Type:          pulumi.String("String"),
		InsecureValue: cluster.Arn,
		Tags:          tags.Name(paramName),
	}, opts...)
	if err != nil {
		return nil, err
	}

	for i, cidr := range args.ApiAllowedCidrs {
		ruleName := fmt.Sprintf("%s-api-ingress-%d", name, i)
		_, err = awsvpc.NewSecurityGroupIngressRule(ctx, ruleName, &awsvpc.SecurityGroupIngressRuleArgs{
			SecurityGroupId: cluster.VpcConfig.ClusterSecurityGroupId().Elem(),
			CidrIpv4:        cidr.ToStringOutput(),
			IpProtocol:      pulumi.String("tcp"),
			FromPort:        pulumi.Int(443),
			ToPort:          pulumi.Int(443),
			Description:     pulumi.String("Kubernetes API from VPN/ops"),
			Tags:            tags.Name(ruleName),
		}, opts...)
		if err != nil {
			return nil, err
		}
	}

	// OIDC provider — thumbprint is the stable AWS intermediate CA for EKS OIDC endpoints.
	oidcIssuer := cluster.Identities.Index(pulumi.Int(0)).Oidcs().Index(pulumi.Int(0)).Issuer().Elem()

	oidcProvider, err := iam.NewOpenIdConnectProvider(ctx, fmt.Sprintf("%s-oidc", name), &iam.OpenIdConnectProviderArgs{
		Url:             oidcIssuer,
		ClientIdLists:   pulumi.StringArray{pulumi.String("sts.amazonaws.com")},
		ThumbprintLists: pulumi.StringArray{pulumi.String("9e99a48a9960b14926bb7f3b02e22da2b0ab7280")},
		Tags:            tags.Name(fmt.Sprintf("%s-oidc", name)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	// Managed node group
	nodeGroup, err := awseks.NewNodeGroup(ctx, fmt.Sprintf("%s-nodes", name), &awseks.NodeGroupArgs{
		ClusterName:   cluster.Name,
		NodeRoleArn:   args.NodeRoleArn,
		SubnetIds:     args.PrivateSubnetIds,
		InstanceTypes: pulumi.StringArray{pulumi.String(args.InstanceType)},
		ScalingConfig: &awseks.NodeGroupScalingConfigArgs{
			DesiredSize: pulumi.Int(args.NodeCount),
			MinSize:     pulumi.Int(1),
			MaxSize:     pulumi.Int(args.NodeCount + 2),
		},
		Tags: roleTags(fmt.Sprintf("%s-nodes", name)),
	}, append(opts, pulumi.DependsOn([]pulumi.Resource{cluster}))...)
	if err != nil {
		return nil, err
	}

	// Pod Identity agent add-on (DaemonSet; needs nodes).
	_, err = awseks.NewAddon(ctx, fmt.Sprintf("%s-pod-identity-agent", name), &awseks.AddonArgs{
		ClusterName:              cluster.Name,
		AddonName:                pulumi.String("eks-pod-identity-agent"),
		ResolveConflictsOnCreate: pulumi.String("OVERWRITE"),
		ResolveConflictsOnUpdate: pulumi.String("OVERWRITE"),
		Tags:                     tags.Name(fmt.Sprintf("%s-pod-identity-agent", name)),
	}, append(opts, pulumi.DependsOn([]pulumi.Resource{nodeGroup}))...)
	if err != nil {
		return nil, err
	}

	// External Secrets Operator authenticates through EKS Pod Identity.
	_, err = awseks.NewPodIdentityAssociation(ctx, fmt.Sprintf("%s-external-secrets-pod-identity", name), &awseks.PodIdentityAssociationArgs{
		ClusterName:    cluster.Name,
		Namespace:      pulumi.String("external-secrets"),
		ServiceAccount: pulumi.String("external-secrets"),
		RoleArn:        args.ExternalSecretsRoleArn,
		Tags:           tags.Name(fmt.Sprintf("%s-external-secrets-pod-identity", name)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	accessEntry, err := awseks.NewAccessEntry(ctx, fmt.Sprintf("%s-argocd-access-entry", name), &awseks.AccessEntryArgs{
		ClusterName:  cluster.Name,
		PrincipalArn: args.ArgoCdRoleArn,
		Type:         pulumi.String("STANDARD"),
		Tags:         tags.Name(fmt.Sprintf("%s-argocd-access-entry", name)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	_, err = awseks.NewAccessPolicyAssociation(ctx, fmt.Sprintf("%s-argocd-cluster-admin", name), &awseks.AccessPolicyAssociationArgs{
		ClusterName:  cluster.Name,
		PrincipalArn: args.ArgoCdRoleArn,
		PolicyArn:    pulumi.String(clusterAdminPolicyArn),
		AccessScope:  &awseks.AccessPolicyAssociationAccessScopeArgs{Type: pulumi.String("cluster")},
	}, append(opts, pulumi.DependsOn([]pulumi.Resource{accessEntry}))...)
	if err != nil {
		return nil, err
	}

	// Kubeconfig with aws CLI token auth (no static credentials stored)
	kubeconfig := pulumi.All(cluster.Name, cluster.Endpoint, cluster.CertificateAuthority.Data().Elem()).
		ApplyT(func(vals []interface{}) (string, error) {
			clusterName := vals[0].(string)
			endpoint := vals[1].(string)
			ca := vals[2].(string)
			return fmt.Sprintf(`apiVersion: v1
clusters:
- cluster:
    certificate-authority-data: %s
    server: %s
  name: %s
contexts:
- context:
    cluster: %s
    user: admin
  name: %s
current-context: %s
kind: Config
preferences: {}
users:
- name: admin
  user:
    exec:
      apiVersion: client.authentication.k8s.io/v1beta1
      command: aws
      args:
      - eks
      - get-token
      - --cluster-name
      - %s
`, ca, endpoint, clusterName, clusterName, clusterName, clusterName, clusterName), nil
		}).(pulumi.StringOutput)

	out := &Outputs{
		ClusterName:                 cluster.Name,
		ClusterArn:                  cluster.Arn,
		ClusterEndpoint:             cluster.Endpoint,
		ClusterCertificateAuthority: cluster.CertificateAuthority.Data().Elem(),
		OidcProviderArn:             oidcProvider.Arn,
		ClusterSecurityGroupId:      cluster.VpcConfig.ClusterSecurityGroupId().Elem(),
		Kubeconfig:                  kubeconfig,
	}
	return out, nil
}

func roleTags(resourceName string) pulumi.StringMap {
	t := tags.Name(resourceName)
	t["ClusterRole"] = pulumi.String("apps")
	return t
}
