package eks

import (
	"encoding/json"
	"fmt"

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
}

type Args struct {
	Env              string
	VpcId            pulumi.StringInput
	PrivateSubnetIds pulumi.StringArrayInput
	InstanceType     string
	NodeCount        int
	// ApiAllowedCidrs may reach the private API endpoint on 443 (VPN clients arrive SNATed from the ops VPC).
	ApiAllowedCidrs []string
	// ArgoCd, when non-nil, installs the managed Argo CD capability on this cluster (ops only).
	ArgoCd *ArgoCdArgs
	// ArgoCdRoleArn, when non-nil, grants that remote Argo CD capability role cluster-admin on this cluster (qa/prod).
	ArgoCdRoleArn pulumi.StringInput
}

type Outputs struct {
	ClusterName                 pulumi.StringOutput
	ClusterArn                  pulumi.StringOutput
	ClusterEndpoint             pulumi.StringOutput
	ClusterCertificateAuthority pulumi.StringOutput
	OidcProviderArn             pulumi.StringOutput
	// ArgoCdRoleArn and ArgoCdServerUrl are set only when Args.ArgoCd is non-nil.
	ArgoCdRoleArn   pulumi.StringOutput
	ArgoCdServerUrl pulumi.StringOutput
	// Kubeconfig uses aws eks get-token for authentication (no static credentials).
	Kubeconfig pulumi.StringOutput
}

const clusterAdminPolicyArn = "arn:aws:eks::aws:cluster-access-policy/AmazonEKSClusterAdminPolicy"

func New(ctx *pulumi.Context, args Args, opts ...pulumi.ResourceOption) (*Outputs, error) {
	env := args.Env

	// Cluster IAM role
	clusterRoleDoc, err := json.Marshal(map[string]interface{}{
		"Version": "2012-10-17",
		"Statement": []map[string]interface{}{
			{
				"Effect":    "Allow",
				"Principal": map[string]string{"Service": "eks.amazonaws.com"},
				"Action":    "sts:AssumeRole",
			},
		},
	})
	if err != nil {
		return nil, err
	}

	clusterRole, err := iam.NewRole(ctx, fmt.Sprintf("%s-cluster-role", env), &iam.RoleArgs{
		AssumeRolePolicy: pulumi.String(string(clusterRoleDoc)),
		Tags:             resourceTags(env, fmt.Sprintf("%s-cluster-role", env)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	_, err = iam.NewRolePolicyAttachment(ctx, fmt.Sprintf("%s-cluster-policy", env), &iam.RolePolicyAttachmentArgs{
		Role:      clusterRole.Name,
		PolicyArn: pulumi.String("arn:aws:iam::aws:policy/AmazonEKSClusterPolicy"),
	}, opts...)
	if err != nil {
		return nil, err
	}

	// EKS cluster
	cluster, err := awseks.NewCluster(ctx, fmt.Sprintf("%s-cluster", env), &awseks.ClusterArgs{
		RoleArn: clusterRole.Arn,
		VpcConfig: &awseks.ClusterVpcConfigArgs{
			SubnetIds:             args.PrivateSubnetIds,
			EndpointPrivateAccess: pulumi.Bool(true),
			EndpointPublicAccess:  pulumi.Bool(false),
		},
		AccessConfig: &awseks.ClusterAccessConfigArgs{
			AuthenticationMode:                      pulumi.String("API_AND_CONFIG_MAP"),
			BootstrapClusterCreatorAdminPermissions: pulumi.Bool(true),
		},
		Tags: resourceTags(env, fmt.Sprintf("%s-cluster", env)),
	}, append(opts, pulumi.DependsOn([]pulumi.Resource{clusterRole}))...)
	if err != nil {
		return nil, err
	}

	for i, cidr := range args.ApiAllowedCidrs {
		name := fmt.Sprintf("%s-api-ingress-%d", env, i)
		_, err = awsvpc.NewSecurityGroupIngressRule(ctx, name, &awsvpc.SecurityGroupIngressRuleArgs{
			SecurityGroupId: cluster.VpcConfig.ClusterSecurityGroupId().Elem(),
			CidrIpv4:        pulumi.String(cidr),
			IpProtocol:      pulumi.String("tcp"),
			FromPort:        pulumi.Int(443),
			ToPort:          pulumi.Int(443),
			Description:     pulumi.String("Kubernetes API from VPN/ops"),
			Tags:            resourceTags(env, name),
		}, opts...)
		if err != nil {
			return nil, err
		}
	}

	// OIDC provider — thumbprint is the stable AWS intermediate CA for EKS OIDC endpoints.
	oidcIssuer := cluster.Identities.Index(pulumi.Int(0)).Oidcs().Index(pulumi.Int(0)).Issuer().Elem()

	oidcProvider, err := iam.NewOpenIdConnectProvider(ctx, fmt.Sprintf("%s-oidc", env), &iam.OpenIdConnectProviderArgs{
		Url:             oidcIssuer,
		ClientIdLists:   pulumi.StringArray{pulumi.String("sts.amazonaws.com")},
		ThumbprintLists: pulumi.StringArray{pulumi.String("9e99a48a9960b14926bb7f3b02e22da2b0ab7280")},
		Tags:            resourceTags(env, fmt.Sprintf("%s-oidc", env)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	// Node group IAM role
	nodeRoleDoc, err := json.Marshal(map[string]interface{}{
		"Version": "2012-10-17",
		"Statement": []map[string]interface{}{
			{
				"Effect":    "Allow",
				"Principal": map[string]string{"Service": "ec2.amazonaws.com"},
				"Action":    "sts:AssumeRole",
			},
		},
	})
	if err != nil {
		return nil, err
	}

	nodeRole, err := iam.NewRole(ctx, fmt.Sprintf("%s-node-role", env), &iam.RoleArgs{
		AssumeRolePolicy: pulumi.String(string(nodeRoleDoc)),
		Tags:             resourceTags(env, fmt.Sprintf("%s-node-role", env)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	nodePolicies := []string{
		"arn:aws:iam::aws:policy/AmazonEKSWorkerNodePolicy",
		"arn:aws:iam::aws:policy/AmazonEKS_CNI_Policy",
		"arn:aws:iam::aws:policy/AmazonEC2ContainerRegistryReadOnly",
	}
	for i, policy := range nodePolicies {
		_, err = iam.NewRolePolicyAttachment(ctx, fmt.Sprintf("%s-node-policy-%d", env, i), &iam.RolePolicyAttachmentArgs{
			Role:      nodeRole.Name,
			PolicyArn: pulumi.String(policy),
		}, opts...)
		if err != nil {
			return nil, err
		}
	}

	// Managed node group
	nodeGroup, err := awseks.NewNodeGroup(ctx, fmt.Sprintf("%s-nodes", env), &awseks.NodeGroupArgs{
		ClusterName:   cluster.Name,
		NodeRoleArn:   nodeRole.Arn,
		SubnetIds:     args.PrivateSubnetIds,
		InstanceTypes: pulumi.StringArray{pulumi.String(args.InstanceType)},
		ScalingConfig: &awseks.NodeGroupScalingConfigArgs{
			DesiredSize: pulumi.Int(args.NodeCount),
			MinSize:     pulumi.Int(1),
			MaxSize:     pulumi.Int(args.NodeCount + 2),
		},
		Tags: resourceTags(env, fmt.Sprintf("%s-nodes", env)),
	}, append(opts, pulumi.DependsOn([]pulumi.Resource{cluster, nodeRole}))...)
	if err != nil {
		return nil, err
	}

	// Pod Identity agent add-on (DaemonSet; needs nodes).
	_, err = awseks.NewAddon(ctx, fmt.Sprintf("%s-pod-identity-agent", env), &awseks.AddonArgs{
		ClusterName:              cluster.Name,
		AddonName:                pulumi.String("eks-pod-identity-agent"),
		ResolveConflictsOnCreate: pulumi.String("OVERWRITE"),
		ResolveConflictsOnUpdate: pulumi.String("OVERWRITE"),
		Tags:                     resourceTags(env, fmt.Sprintf("%s-pod-identity-agent", env)),
	}, append(opts, pulumi.DependsOn([]pulumi.Resource{nodeGroup}))...)
	if err != nil {
		return nil, err
	}

	out := &Outputs{}

	if args.ArgoCd != nil {
		capRoleDoc, err := json.Marshal(map[string]interface{}{
			"Version": "2012-10-17",
			"Statement": []map[string]interface{}{
				{
					"Effect":    "Allow",
					"Principal": map[string]string{"Service": "capabilities.eks.amazonaws.com"},
					"Action":    []string{"sts:AssumeRole", "sts:TagSession"},
				},
			},
		})
		if err != nil {
			return nil, err
		}

		capRole, err := iam.NewRole(ctx, fmt.Sprintf("%s-argocd-capability-role", env), &iam.RoleArgs{
			AssumeRolePolicy: pulumi.String(string(capRoleDoc)),
			Tags:             resourceTags(env, fmt.Sprintf("%s-argocd-capability-role", env)),
		}, opts...)
		if err != nil {
			return nil, err
		}

		capability, err := awseks.NewCapability(ctx, fmt.Sprintf("%s-argocd", env), &awseks.CapabilityArgs{
			ClusterName:             cluster.Name,
			CapabilityName:          pulumi.String("argocd"),
			Type:                    pulumi.String("ARGOCD"),
			RoleArn:                 capRole.Arn,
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
			Tags: resourceTags(env, fmt.Sprintf("%s-argocd", env)),
		}, append(opts, pulumi.DependsOn([]pulumi.Resource{nodeGroup}))...)
		if err != nil {
			return nil, err
		}

		_, err = awseks.NewAccessPolicyAssociation(ctx, fmt.Sprintf("%s-argocd-cluster-admin", env), &awseks.AccessPolicyAssociationArgs{
			ClusterName:  cluster.Name,
			PrincipalArn: capRole.Arn,
			PolicyArn:    pulumi.String(clusterAdminPolicyArn),
			AccessScope:  &awseks.AccessPolicyAssociationAccessScopeArgs{Type: pulumi.String("cluster")},
		}, append(opts, pulumi.DependsOn([]pulumi.Resource{capability}))...)
		if err != nil {
			return nil, err
		}

		out.ArgoCdRoleArn = capRole.Arn
		out.ArgoCdServerUrl = capability.Configuration.ArgoCd().ServerUrl().Elem()
	}

	if args.ArgoCdRoleArn != nil {
		accessEntry, err := awseks.NewAccessEntry(ctx, fmt.Sprintf("%s-argocd-access-entry", env), &awseks.AccessEntryArgs{
			ClusterName:  cluster.Name,
			PrincipalArn: args.ArgoCdRoleArn,
			Type:         pulumi.String("STANDARD"),
			Tags:         resourceTags(env, fmt.Sprintf("%s-argocd-access-entry", env)),
		}, opts...)
		if err != nil {
			return nil, err
		}

		_, err = awseks.NewAccessPolicyAssociation(ctx, fmt.Sprintf("%s-argocd-cluster-admin", env), &awseks.AccessPolicyAssociationArgs{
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
			name := vals[0].(string)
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
`, ca, endpoint, name, name, name, name, name), nil
		}).(pulumi.StringOutput)

	out.ClusterName = cluster.Name
	out.ClusterArn = cluster.Arn
	out.ClusterEndpoint = cluster.Endpoint
	out.ClusterCertificateAuthority = cluster.CertificateAuthority.Data().Elem()
	out.OidcProviderArn = oidcProvider.Arn
	out.Kubeconfig = kubeconfig
	return out, nil
}

func resourceTags(env, name string) pulumi.StringMap {
	return pulumi.StringMap{
		"Environment": pulumi.String(env),
		"ManagedBy":   pulumi.String("Pulumi"),
		"Name":        pulumi.String(name),
	}
}
