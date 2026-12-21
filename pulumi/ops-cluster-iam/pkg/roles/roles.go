// Package roles creates the IAM roles of an EKS cluster. They live outside the ops-cluster
// and app-cluster projects so that destroying and recreating the cluster keeps their ARNs stable.
package roles

import (
	"encoding/json"
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/ops-cluster-iam/pkg/tags"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

type Args struct {
	// Name prefixes every resource created here; the EKS cluster is named "<Name>-cluster".
	Name string
	// Region is the AWS region; it scopes the Karpenter controller policies.
	Region string
	// ExternalDnsZoneIds are the Route53 hosted zones ExternalDNS may change (the dns project's ops.internal and ops.adammertz.com zones).
	ExternalDnsZoneIds pulumi.StringArrayInput
}

type Outputs struct {
	ClusterRoleArn         pulumi.StringOutput
	NodeRoleArn            pulumi.StringOutput
	ArgoCdRoleArn          pulumi.StringOutput
	ExternalSecretsRoleArn pulumi.StringOutput

	KarpenterControllerRoleArn pulumi.StringOutput
	KarpenterNodeRoleArn       pulumi.StringOutput

	EbsCsiDriverRoleArn pulumi.StringOutput

	ExternalDnsRoleArn pulumi.StringOutput
}

// podIdentityTrustPolicy is the trust policy of every role assumed through EKS Pod Identity.
func podIdentityTrustPolicy() (string, error) {
	b, err := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []any{map[string]any{
			"Effect":    "Allow",
			"Principal": map[string]any{"Service": "pods.eks.amazonaws.com"},
			"Action":    []string{"sts:AssumeRole", "sts:TagSession"},
		}},
	})
	return string(b), err
}

// ssmReadPolicy grants read-only access to the SSM parameters under /<clusterName>/.
func ssmReadPolicy(clusterName string) (string, error) {
	b, err := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []any{map[string]any{
			"Effect":   "Allow",
			"Action":   []string{"ssm:GetParameter", "ssm:GetParameters", "ssm:GetParametersByPath"},
			"Resource": fmt.Sprintf("arn:aws:ssm:*:*:parameter/%s/*", clusterName),
		}},
	})
	return string(b), err
}

// externalDnsPolicy lets ExternalDNS list hosted zones and read/change records only in the given zones.
func externalDnsPolicy(zoneIds []string) (string, error) {
	arns := make([]string, 0, len(zoneIds))
	for _, id := range zoneIds {
		arns = append(arns, "arn:aws:route53:::hostedzone/"+id)
	}
	b, err := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []any{
			map[string]any{
				"Effect":   "Allow",
				"Action":   []string{"route53:ChangeResourceRecordSets", "route53:ListResourceRecordSets", "route53:ListTagsForResources"},
				"Resource": arns,
			},
			map[string]any{
				"Effect":   "Allow",
				"Action":   []string{"route53:ListHostedZones"},
				"Resource": "*",
			},
		},
	})
	return string(b), err
}

func New(ctx *pulumi.Context, args Args, opts ...pulumi.ResourceOption) (*Outputs, error) {
	name := args.Name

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

	clusterRole, err := iam.NewRole(ctx, fmt.Sprintf("%s-cluster-role", name), &iam.RoleArgs{
		AssumeRolePolicy: pulumi.String(string(clusterRoleDoc)),
		Tags:             tags.Name(fmt.Sprintf("%s-cluster-role", name)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	_, err = iam.NewRolePolicyAttachment(ctx, fmt.Sprintf("%s-cluster-policy", name), &iam.RolePolicyAttachmentArgs{
		Role:      clusterRole.Name,
		PolicyArn: pulumi.String("arn:aws:iam::aws:policy/AmazonEKSClusterPolicy"),
	}, opts...)
	if err != nil {
		return nil, err
	}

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

	nodeRole, err := iam.NewRole(ctx, fmt.Sprintf("%s-node-role", name), &iam.RoleArgs{
		AssumeRolePolicy: pulumi.String(string(nodeRoleDoc)),
		Tags:             tags.Name(fmt.Sprintf("%s-node-role", name)),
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
		_, err = iam.NewRolePolicyAttachment(ctx, fmt.Sprintf("%s-node-policy-%d", name, i), &iam.RolePolicyAttachmentArgs{
			Role:      nodeRole.Name,
			PolicyArn: pulumi.String(policy),
		}, opts...)
		if err != nil {
			return nil, err
		}
	}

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

	capRole, err := iam.NewRole(ctx, fmt.Sprintf("%s-argocd-capability-role", name), &iam.RoleArgs{
		AssumeRolePolicy: pulumi.String(string(capRoleDoc)),
		Tags:             tags.Name(fmt.Sprintf("%s-argocd-capability-role", name)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	// The EKS cluster is named "<Name>-cluster" (eks.New in pulumi/ops-cluster); the SSM read scope follows it.
	clusterName := fmt.Sprintf("%s-cluster", name)

	podIdentityDoc, err := podIdentityTrustPolicy()
	if err != nil {
		return nil, err
	}

	esoRole, err := iam.NewRole(ctx, fmt.Sprintf("%s-external-secrets-role", name), &iam.RoleArgs{
		AssumeRolePolicy: pulumi.String(podIdentityDoc),
		Tags:             tags.Name(fmt.Sprintf("%s-external-secrets-role", name)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	ssmDoc, err := ssmReadPolicy(clusterName)
	if err != nil {
		return nil, err
	}

	_, err = iam.NewRolePolicy(ctx, fmt.Sprintf("%s-external-secrets-ssm-read", name), &iam.RolePolicyArgs{
		Role:   esoRole.ID(),
		Policy: pulumi.String(ssmDoc),
	}, opts...)
	if err != nil {
		return nil, err
	}

	assumeAppsDoc, err := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []any{map[string]any{
			"Effect":   "Allow",
			"Action":   []string{"sts:AssumeRole", "sts:TagSession"},
			"Resource": "arn:aws:iam::*:role/*-apps-external-secrets-role-*",
		}},
	})
	if err != nil {
		return nil, err
	}

	_, err = iam.NewRolePolicy(ctx, fmt.Sprintf("%s-external-secrets-assume-apps", name), &iam.RolePolicyArgs{
		Role:   esoRole.ID(),
		Policy: pulumi.String(string(assumeAppsDoc)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	// The role name is fixed because ops-cluster/karpenter/nodepools/ephemeral.yaml references it.
	karpenterNodeName := fmt.Sprintf("%s-karpenter-node", clusterName)
	karpenterNodeRole, err := iam.NewRole(ctx, fmt.Sprintf("%s-karpenter-node-role", name), &iam.RoleArgs{
		Name:             pulumi.String(karpenterNodeName),
		AssumeRolePolicy: pulumi.String(string(nodeRoleDoc)),
		Tags:             tags.Name(fmt.Sprintf("%s-karpenter-node-role", name)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	karpenterNodePolicies := []string{
		"arn:aws:iam::aws:policy/AmazonEKSWorkerNodePolicy",
		"arn:aws:iam::aws:policy/AmazonEKS_CNI_Policy",
		"arn:aws:iam::aws:policy/AmazonEC2ContainerRegistryPullOnly",
		"arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore",
	}
	for i, policy := range karpenterNodePolicies {
		_, err = iam.NewRolePolicyAttachment(ctx, fmt.Sprintf("%s-karpenter-node-policy-%d", name, i), &iam.RolePolicyAttachmentArgs{
			Role:      karpenterNodeRole.Name,
			PolicyArn: pulumi.String(policy),
		}, opts...)
		if err != nil {
			return nil, err
		}
	}

	karpenterControllerRole, err := iam.NewRole(ctx, fmt.Sprintf("%s-karpenter-controller-role", name), &iam.RoleArgs{
		AssumeRolePolicy: pulumi.String(podIdentityDoc),
		Tags:             tags.Name(fmt.Sprintf("%s-karpenter-controller-role", name)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	karpenterPolicies, err := karpenterControllerPolicies(clusterName, args.Region, karpenterNodeName, fmt.Sprintf("%s-karpenter", clusterName))
	if err != nil {
		return nil, err
	}
	for _, p := range karpenterPolicies {
		_, err = iam.NewRolePolicy(ctx, fmt.Sprintf("%s-karpenter-%s", name, p.Suffix), &iam.RolePolicyArgs{
			Role:   karpenterControllerRole.ID(),
			Policy: pulumi.String(p.Document),
		}, opts...)
		if err != nil {
			return nil, err
		}
	}

	ebsCsiRole, err := iam.NewRole(ctx, fmt.Sprintf("%s-ebs-csi-driver-role", name), &iam.RoleArgs{
		AssumeRolePolicy: pulumi.String(podIdentityDoc),
		Tags:             tags.Name(fmt.Sprintf("%s-ebs-csi-driver-role", name)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	_, err = iam.NewRolePolicyAttachment(ctx, fmt.Sprintf("%s-ebs-csi-driver-policy", name), &iam.RolePolicyAttachmentArgs{
		Role:      ebsCsiRole.Name,
		PolicyArn: pulumi.String("arn:aws:iam::aws:policy/service-role/AmazonEBSCSIDriverPolicy"),
	}, opts...)
	if err != nil {
		return nil, err
	}

	externalDnsRole, err := iam.NewRole(ctx, fmt.Sprintf("%s-external-dns-role", name), &iam.RoleArgs{
		AssumeRolePolicy: pulumi.String(podIdentityDoc),
		Tags:             tags.Name(fmt.Sprintf("%s-external-dns-role", name)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	_, err = iam.NewRolePolicy(ctx, fmt.Sprintf("%s-external-dns-route53", name), &iam.RolePolicyArgs{
		Role:   externalDnsRole.ID(),
		Policy: args.ExternalDnsZoneIds.ToStringArrayOutput().ApplyT(externalDnsPolicy).(pulumi.StringOutput),
	}, opts...)
	if err != nil {
		return nil, err
	}

	return &Outputs{
		ExternalDnsRoleArn:         externalDnsRole.Arn,
		ClusterRoleArn:             clusterRole.Arn,
		NodeRoleArn:                nodeRole.Arn,
		ArgoCdRoleArn:              capRole.Arn,
		ExternalSecretsRoleArn:     esoRole.Arn,
		KarpenterControllerRoleArn: karpenterControllerRole.Arn,
		KarpenterNodeRoleArn:       karpenterNodeRole.Arn,
		EbsCsiDriverRoleArn:        ebsCsiRole.Arn,
	}, nil
}
