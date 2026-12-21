package eks

import (
	"encoding/json"
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/ops-cluster/pkg/tags"
	awseks "github.com/pulumi/pulumi-aws/sdk/v7/go/aws/eks"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ssm"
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

type Args struct {
	// Name prefixes every resource created here; the EKS cluster itself is named "<Name>-cluster".
	Name             string
	VpcId            pulumi.StringInput
	PrivateSubnetIds pulumi.StringArrayInput
	InstanceType     string
	NodeCount        int
	// ApiAllowedCidrs may reach the private API endpoint on 443 (VPN clients arrive SNATed from the ops VPC).
	ApiAllowedCidrs pulumi.StringArray
	// ArgoCd configures the managed Argo CD capability installed on this cluster.
	ArgoCd ArgoCdArgs
	// ClusterRoleArn and NodeRoleArn are owned by the ops-cluster-iam project so they survive cluster destroy.
	ClusterRoleArn pulumi.StringInput
	NodeRoleArn    pulumi.StringInput
	// ExternalSecretsRoleArn is this cluster's External Secrets role (from the ops-cluster-iam project), bound to external-secrets/external-secrets via Pod Identity.
	ExternalSecretsRoleArn pulumi.StringInput
	// LokiRoleArn is this cluster's Loki role (from the ops-cluster-observability project), bound to monitoring/loki via Pod Identity.
	LokiRoleArn pulumi.StringInput
	// ExternalDnsRoleArn is this cluster's ExternalDNS role (from the ops-cluster-iam project), bound to external-dns/external-dns via Pod Identity.
	ExternalDnsRoleArn pulumi.StringInput
	// EbsCsiDriverRoleArn is this cluster's EBS CSI driver role (from the ops-cluster-iam project), bound to kube-system/ebs-csi-controller-sa via Pod Identity.
	EbsCsiDriverRoleArn pulumi.StringInput
}

type Outputs struct {
	ClusterName                 pulumi.StringOutput
	ClusterArn                  pulumi.StringOutput
	ClusterEndpoint             pulumi.StringOutput
	ClusterCertificateAuthority pulumi.StringOutput
	OidcProviderArn             pulumi.StringOutput
	// ClusterSecurityGroupId is the EKS-managed security group on the control plane ENIs, nodes and pods.
	ClusterSecurityGroupId pulumi.StringOutput
	// NodeGroupAsgName is the Auto Scaling group behind the managed node group; NLB target groups attach to it.
	NodeGroupAsgName pulumi.StringOutput
	// ArgoCdServerUrl is the AWS-hosted Argo CD UI URL.
	ArgoCdServerUrl pulumi.StringOutput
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
		Labels:        pulumi.StringMap{"workload": pulumi.String("infrastructure")},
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

	// Pin cert-manager's Deployments to the managed node group (keys per the add-on's configuration schema; startupapicheck is not configurable).
	infraNodes := map[string]string{"workload": "infrastructure"}
	certManagerConfig, err := json.Marshal(map[string]any{
		"nodeSelector": infraNodes,
		"cainjector":   map[string]any{"nodeSelector": infraNodes},
		"webhook":      map[string]any{"nodeSelector": infraNodes},
	})
	if err != nil {
		return nil, err
	}

	// cert-manager community add-on (controller, cainjector and webhook need nodes; pinned to the infrastructure node group).
	_, err = awseks.NewAddon(ctx, fmt.Sprintf("%s-cert-manager", name), &awseks.AddonArgs{
		ClusterName:              cluster.Name,
		AddonName:                pulumi.String("cert-manager"),
		ConfigurationValues:      pulumi.String(string(certManagerConfig)),
		ResolveConflictsOnCreate: pulumi.String("OVERWRITE"),
		ResolveConflictsOnUpdate: pulumi.String("OVERWRITE"),
		Tags:                     tags.Name(fmt.Sprintf("%s-cert-manager", name)),
	}, append(opts, pulumi.DependsOn([]pulumi.Resource{nodeGroup}))...)
	if err != nil {
		return nil, err
	}

	ebsCsiConfig, err := json.Marshal(map[string]any{
		"controller": map[string]any{"nodeSelector": infraNodes},
	})
	if err != nil {
		return nil, err
	}

	// EBS CSI driver add-on (controller pinned to the infrastructure node group; provisions the gp3 volumes for Prometheus and Grafana).
	_, err = awseks.NewAddon(ctx, fmt.Sprintf("%s-ebs-csi-driver", name), &awseks.AddonArgs{
		ClusterName:         cluster.Name,
		AddonName:           pulumi.String("aws-ebs-csi-driver"),
		ConfigurationValues: pulumi.String(string(ebsCsiConfig)),
		PodIdentityAssociations: awseks.AddonPodIdentityAssociationArray{
			&awseks.AddonPodIdentityAssociationArgs{
				RoleArn:        args.EbsCsiDriverRoleArn,
				ServiceAccount: pulumi.String("ebs-csi-controller-sa"),
			},
		},
		ResolveConflictsOnCreate: pulumi.String("OVERWRITE"),
		ResolveConflictsOnUpdate: pulumi.String("OVERWRITE"),
		Tags:                     tags.Name(fmt.Sprintf("%s-ebs-csi-driver", name)),
	}, append(opts, pulumi.DependsOn([]pulumi.Resource{nodeGroup}))...)
	if err != nil {
		return nil, err
	}

	corednsConfig, err := json.Marshal(map[string]any{
		"replicaCount":        2,
		"nodeSelector":        infraNodes,
		"podDisruptionBudget": map[string]any{"enabled": true, "maxUnavailable": 1},
		"topologySpreadConstraints": []any{map[string]any{
			"maxSkew":           1,
			"topologyKey":       "topology.kubernetes.io/zone",
			"whenUnsatisfiable": "DoNotSchedule",
			"labelSelector":     map[string]any{"matchLabels": map[string]string{"k8s-app": "kube-dns"}},
		}},
	})
	if err != nil {
		return nil, err
	}

	// CoreDNS as a managed add-on: 2 replicas spread across zones with a PDB, pinned to the infrastructure node group (adopts the self-managed CoreDNS that EKS installs at cluster creation).
	_, err = awseks.NewAddon(ctx, fmt.Sprintf("%s-coredns", name), &awseks.AddonArgs{
		ClusterName:              cluster.Name,
		AddonName:                pulumi.String("coredns"),
		ConfigurationValues:      pulumi.String(string(corednsConfig)),
		ResolveConflictsOnCreate: pulumi.String("OVERWRITE"),
		ResolveConflictsOnUpdate: pulumi.String("OVERWRITE"),
		Tags:                     tags.Name(fmt.Sprintf("%s-coredns", name)),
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

	// Loki authenticates to S3 through EKS Pod Identity.
	_, err = awseks.NewPodIdentityAssociation(ctx, fmt.Sprintf("%s-loki-pod-identity", name), &awseks.PodIdentityAssociationArgs{
		ClusterName:    cluster.Name,
		Namespace:      pulumi.String("monitoring"),
		ServiceAccount: pulumi.String("loki"),
		RoleArn:        args.LokiRoleArn,
		Tags:           tags.Name(fmt.Sprintf("%s-loki-pod-identity", name)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	// ExternalDNS authenticates to Route53 through EKS Pod Identity.
	_, err = awseks.NewPodIdentityAssociation(ctx, fmt.Sprintf("%s-external-dns-pod-identity", name), &awseks.PodIdentityAssociationArgs{
		ClusterName:    cluster.Name,
		Namespace:      pulumi.String("external-dns"),
		ServiceAccount: pulumi.String("external-dns"),
		RoleArn:        args.ExternalDnsRoleArn,
		Tags:           tags.Name(fmt.Sprintf("%s-external-dns-pod-identity", name)),
	}, opts...)
	if err != nil {
		return nil, err
	}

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
		NodeGroupAsgName:            nodeGroup.Resources.Index(pulumi.Int(0)).AutoscalingGroups().Index(pulumi.Int(0)).Name().Elem(),
		ArgoCdServerUrl:             capability.Configuration.ArgoCd().ServerUrl().Elem(),
		Kubeconfig:                  kubeconfig,
	}
	return out, nil
}

func roleTags(resourceName string) pulumi.StringMap {
	t := tags.Name(resourceName)
	t["ClusterRole"] = pulumi.String("ops")
	return t
}
