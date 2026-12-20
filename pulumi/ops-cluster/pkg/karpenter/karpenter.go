// Package karpenter creates the AWS side of Karpenter on the ops cluster: the controller's Pod Identity
// association, the access entry that lets Karpenter-launched nodes join, and the interruption queue.
package karpenter

import (
	"encoding/json"
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/ops-cluster/pkg/tags"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	awseks "github.com/pulumi/pulumi-aws/sdk/v7/go/aws/eks"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/sqs"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

type Args struct {
	Name              string // "ops"; the cluster is "<Name>-cluster"
	ClusterName       pulumi.StringInput
	ControllerRoleArn pulumi.StringInput // from the ops-cluster-iam stack
	NodeRoleArn       pulumi.StringInput // from the ops-cluster-iam stack; role name ops-cluster-karpenter-node
}

type Outputs struct{ InterruptionQueueName pulumi.StringOutput }

type eventSource struct{ suffix, source, detailType string }

var eventSources = []eventSource{
	{"health", "aws.health", "AWS Health Event"},
	{"spot-interruption", "aws.ec2", "EC2 Spot Instance Interruption Warning"},
	{"rebalance", "aws.ec2", "EC2 Instance Rebalance Recommendation"},
	{"state-change", "aws.ec2", "EC2 Instance State-change Notification"},
	{"capacity-reservation", "aws.ec2", "EC2 Capacity Reservation Instance Interruption Warning"},
}

func New(ctx *pulumi.Context, args Args, opts ...pulumi.ResourceOption) (*Outputs, error) {
	name := args.Name

	piaName := fmt.Sprintf("%s-karpenter-pod-identity", name)
	if _, err := awseks.NewPodIdentityAssociation(ctx, piaName, &awseks.PodIdentityAssociationArgs{
		ClusterName:    args.ClusterName,
		Namespace:      pulumi.String("kube-system"),
		ServiceAccount: pulumi.String("karpenter"),
		RoleArn:        args.ControllerRoleArn,
		Tags:           tags.Name(piaName),
	}, opts...); err != nil {
		return nil, err
	}

	accessName := fmt.Sprintf("%s-karpenter-node-access", name)
	if _, err := awseks.NewAccessEntry(ctx, accessName, &awseks.AccessEntryArgs{
		ClusterName:  args.ClusterName,
		PrincipalArn: args.NodeRoleArn,
		Type:         pulumi.String("EC2_LINUX"),
		Tags:         tags.Name(accessName),
	}, opts...); err != nil {
		return nil, err
	}

	queueName := fmt.Sprintf("%s-karpenter-interruption", name)
	queue, err := sqs.NewQueue(ctx, queueName, &sqs.QueueArgs{
		Name:                    pulumi.String(fmt.Sprintf("%s-cluster-karpenter", name)),
		MessageRetentionSeconds: pulumi.Int(300),
		SqsManagedSseEnabled:    pulumi.Bool(true),
		Tags:                    tags.Name(queueName),
	}, opts...)
	if err != nil {
		return nil, err
	}

	policy := queue.Arn.ApplyT(func(arn string) (string, error) {
		b, err := json.Marshal(map[string]any{
			"Version": "2012-10-17",
			"Id":      "EC2InterruptionPolicy",
			"Statement": []map[string]any{
				{
					"Effect":    "Allow",
					"Principal": map[string]any{"Service": []string{"events.amazonaws.com", "sqs.amazonaws.com"}},
					"Action":    "sqs:SendMessage",
					"Resource":  arn,
				},
				{
					"Sid":       "DenyHTTP",
					"Effect":    "Deny",
					"Principal": "*",
					"Action":    "sqs:*",
					"Resource":  arn,
					"Condition": map[string]any{"Bool": map[string]string{"aws:SecureTransport": "false"}},
				},
			},
		})
		return string(b), err
	}).(pulumi.StringOutput)
	if _, err := sqs.NewQueuePolicy(ctx, fmt.Sprintf("%s-karpenter-interruption-policy", name), &sqs.QueuePolicyArgs{
		QueueUrl: queue.Url,
		Policy:   policy,
	}, opts...); err != nil {
		return nil, err
	}

	for _, e := range eventSources {
		pattern, err := json.Marshal(map[string][]string{"source": {e.source}, "detail-type": {e.detailType}})
		if err != nil {
			return nil, err
		}
		ruleName := fmt.Sprintf("%s-karpenter-%s", name, e.suffix)
		rule, err := cloudwatch.NewEventRule(ctx, ruleName, &cloudwatch.EventRuleArgs{
			EventPattern: pulumi.String(pattern),
			Tags:         tags.Name(ruleName),
		}, opts...)
		if err != nil {
			return nil, err
		}
		if _, err := cloudwatch.NewEventTarget(ctx, ruleName+"-target", &cloudwatch.EventTargetArgs{
			Rule:     rule.Name,
			Arn:      queue.Arn,
			TargetId: pulumi.String("KarpenterInterruptionQueueTarget"),
		}, opts...); err != nil {
			return nil, err
		}
	}

	return &Outputs{InterruptionQueueName: queue.Name}, nil
}
