package eks

import (
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/clusters/pkg/tags"
	awseks "github.com/pulumi/pulumi-aws/sdk/v7/go/aws/eks"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	awsvpc "github.com/pulumi/pulumi-aws/sdk/v7/go/aws/vpc"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// ArgoCdArgs configures the managed Argo CD capability.
type ArgoCdArgs struct {
	IdcInstanceArn string
	IdcRegion      string
	// AdminGroupId is the Identity Center group mapped to the Argo CD ADMIN role.
	AdminGroupId string
	// RoleArn is the capability role, owned by the ops-cluster-iam project.
	RoleArn pulumi.StringInput
}

// ClusterRole is the use case a cluster serves.
type ClusterRole string

const (
	// RoleOps hosts Argo CD, observability and CI/CD tooling.
	RoleOps ClusterRole = "ops"
	// RoleApps hosts team workloads behind Envoy.
	RoleApps ClusterRole = "apps"
)

type Args struct {
	// Name is the EKS cluster name and the prefix for every resource created here.
	Name             string
	Role             ClusterRole
	VpcId            pulumi.StringInput
	PrivateSubnetIds pulumi.StringArrayInput
	InstanceType     string
	NodeCount        int
	// ApiAllowedCidrs may reach the private API endpoint on 443 (VPN clients arrive SNATed from the ops VPC).
	ApiAllowedCidrs pulumi.StringArray
	// ArgoCd, when non-nil, installs the managed Argo CD capability on this cluster (ops role only).
	ArgoCd *ArgoCdArgs
	// ArgoCdRoleArn, when non-nil, grants that remote Argo CD capability role cluster-admin on this cluster (apps role only).
	ArgoCdRoleArn pulumi.StringInput
	// ClusterRoleArn and NodeRoleArn are owned by the ops-/app-cluster-iam projects so they survive cluster destroy.
	ClusterRoleArn pulumi.StringInput
	NodeRoleArn    pulumi.StringInput
}

type Outputs struct {
	ClusterName                 pulumi.StringOutput
	ClusterArn                  pulumi.StringOutput
	ClusterEndpoint             pulumi.StringOutput
	ClusterCertificateAuthority pulumi.StringOutput
	OidcProviderArn             pulumi.StringOutput
	// ClusterSecurityGroupId is the EKS-managed security group on the control plane ENIs, nodes and pods.
	ClusterSecurityGroupId pulumi.StringOutput
	// ArgoCdServerUrl is set only when Args.ArgoCd is non-nil.
	ArgoCdServerUrl pulumi.StringOutput
	// Kubeconfig uses aws eks get-token for authentication (no static credentials).
	Kubeconfig pulumi.StringOutput
}

const clusterAdminPolicyArn = "arn:aws:eks::aws:cluster-access-policy/AmazonEKSClusterAdminPolicy"

func New(ctx *pulumi.Context, args Args, opts ...pulumi.ResourceOption) (*Outputs, error) {
	name := args.Name

	// EKS cluster
	cluster, err := awseks.NewCluster(ctx, fmt.Sprintf("%s-cluster", name), &awseks.ClusterArgs{
		Name:    pulumi.String(name),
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
		Tags: roleTags(fmt.Sprintf("%s-cluster", name), args.Role),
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
		Tags: roleTags(fmt.Sprintf("%s-nodes", name), args.Role),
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

	out := &Outputs{}

	if args.ArgoCd != nil {
		capability, err := awseks.NewCapability(ctx, fmt.Sprintf("%s-argocd", name), &awseks.CapabilityArgs{
			ClusterName:             cluster.Name,
			CapabilityName:          pulumi.String("argocd"),
			Type:                    pulumi.String("ARGOCD"),
			RoleArn:                 args.ArgoCd.RoleArn,
			DeletePropagationPolicy: pulumi.String("RETAIN"),
			Configuration: &awseks.CapabilityConfigurationArgs{
				ArgoCd: &awseks.CapabilityConfigurationArgoCdArgs{
					Namespace: pulumi.String("argocd"),
					AwsIdc: &awseks.CapabilityConfigurationArgoCdAwsIdcArgs{
						IdcInstanceArn: pulumi.String(args.ArgoCd.IdcInstanceArn),
						IdcRegion:      pulumi.String(args.ArgoCd.IdcRegion),
					},
					RbacRoleMappings: awseks.CapabilityConfigurationArgoCdRbacRoleMappingArray{
						&awseks.CapabilityConfigurationArgoCdRbacRoleMappingArgs{
							Role: pulumi.String("ADMIN"),
							Identities: awseks.CapabilityConfigurationArgoCdRbacRoleMappingIdentityArray{
								&awseks.CapabilityConfigurationArgoCdRbacRoleMappingIdentityArgs{
									Id:   pulumi.String(args.ArgoCd.AdminGroupId),
									Type: pulumi.String("SSO_GROUP"),
								},
							},
						},
					},
				},
			},
			Tags: tags.Name(fmt.Sprintf("%s-argocd", name)),
		}, append(opts, pulumi.DependsOn([]pulumi.Resource{nodeGroup}))...)
		if err != nil {
			return nil, err
		}

		_, err = awseks.NewAccessPolicyAssociation(ctx, fmt.Sprintf("%s-argocd-cluster-admin", name), &awseks.AccessPolicyAssociationArgs{
			ClusterName:  cluster.Name,
			PrincipalArn: args.ArgoCd.RoleArn,
			PolicyArn:    pulumi.String(clusterAdminPolicyArn),
			AccessScope:  &awseks.AccessPolicyAssociationAccessScopeArgs{Type: pulumi.String("cluster")},
		}, append(opts, pulumi.DependsOn([]pulumi.Resource{capability}))...)
		if err != nil {
			return nil, err
		}

		out.ArgoCdServerUrl = capability.Configuration.ArgoCd().ServerUrl().Elem()
	}

	if args.ArgoCdRoleArn != nil {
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

	out.ClusterName = cluster.Name
	out.ClusterArn = cluster.Arn
	out.ClusterEndpoint = cluster.Endpoint
	out.ClusterCertificateAuthority = cluster.CertificateAuthority.Data().Elem()
	out.OidcProviderArn = oidcProvider.Arn
	out.ClusterSecurityGroupId = cluster.VpcConfig.ClusterSecurityGroupId().Elem()
	out.Kubeconfig = kubeconfig
	return out, nil
}

func roleTags(resourceName string, role ClusterRole) pulumi.StringMap {
	t := tags.Name(resourceName)
	t["ClusterRole"] = pulumi.String(string(role))
	return t
}
