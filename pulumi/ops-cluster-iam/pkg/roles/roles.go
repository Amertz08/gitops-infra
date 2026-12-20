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
}

type Outputs struct {
	ClusterRoleArn         pulumi.StringOutput
	NodeRoleArn            pulumi.StringOutput
	LbcRoleArn             pulumi.StringOutput
	LbcRoleName            pulumi.StringOutput
	ArgoCdRoleArn          pulumi.StringOutput
	ExternalSecretsRoleArn pulumi.StringOutput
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

	lbcRoleDoc, err := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []any{map[string]any{
			"Effect":    "Allow",
			"Principal": map[string]any{"Service": "pods.eks.amazonaws.com"},
			"Action":    []string{"sts:AssumeRole", "sts:TagSession"},
		}},
	})
	if err != nil {
		return nil, err
	}

	lbcRole, err := iam.NewRole(ctx, fmt.Sprintf("%s-lbc-role", name), &iam.RoleArgs{
		AssumeRolePolicy: pulumi.String(string(lbcRoleDoc)),
		Tags:             tags.Name(fmt.Sprintf("%s-lbc-role", name)),
	}, opts...)
	if err != nil {
		return nil, err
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

	esoDoc, err := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []any{map[string]any{
			"Effect":    "Allow",
			"Principal": map[string]any{"Service": "pods.eks.amazonaws.com"},
			"Action":    []string{"sts:AssumeRole", "sts:TagSession"},
		}},
	})
	if err != nil {
		return nil, err
	}

	esoRole, err := iam.NewRole(ctx, fmt.Sprintf("%s-external-secrets-role", name), &iam.RoleArgs{
		AssumeRolePolicy: pulumi.String(string(esoDoc)),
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

	return &Outputs{
		ClusterRoleArn:         clusterRole.Arn,
		NodeRoleArn:            nodeRole.Arn,
		LbcRoleArn:             lbcRole.Arn,
		LbcRoleName:            lbcRole.Name,
		ArgoCdRoleArn:          capRole.Arn,
		ExternalSecretsRoleArn: esoRole.Arn,
	}, nil
}
