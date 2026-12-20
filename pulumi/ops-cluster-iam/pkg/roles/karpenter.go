package roles

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// The Karpenter controller policies are the upstream karpenter-provider-aws v1.15.5 cloudformation.yaml
// policies with partition "aws" and account "*". ZonalShift is omitted: settings.enableZonalShift stays false.

const karpenterNodeLifecycleTmpl = `{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Sid": "AllowScopedEC2InstanceAccessActions",
      "Effect": "Allow",
      "Resource": [
        "arn:aws:ec2:{{REGION}}::image/*",
        "arn:aws:ec2:{{REGION}}::snapshot/*",
        "arn:aws:ec2:{{REGION}}:*:security-group/*",
        "arn:aws:ec2:{{REGION}}:*:subnet/*",
        "arn:aws:ec2:{{REGION}}:*:capacity-reservation/*",
        "arn:aws:ec2:{{REGION}}:*:placement-group/*"
      ],
      "Action": [
        "ec2:RunInstances",
        "ec2:CreateFleet"
      ]
    },
    {
      "Sid": "AllowScopedEC2LaunchTemplateAccessActions",
      "Effect": "Allow",
      "Resource": "arn:aws:ec2:{{REGION}}:*:launch-template/*",
      "Action": [
        "ec2:RunInstances",
        "ec2:CreateFleet"
      ],
      "Condition": {
        "StringEquals": {
          "aws:ResourceTag/kubernetes.io/cluster/{{CLUSTER}}": "owned"
        },
        "StringLike": {
          "aws:ResourceTag/karpenter.sh/nodepool": "*"
        }
      }
    },
    {
      "Sid": "AllowScopedEC2InstanceActionsWithTags",
      "Effect": "Allow",
      "Resource": [
        "arn:aws:ec2:{{REGION}}:*:fleet/*",
        "arn:aws:ec2:{{REGION}}:*:instance/*",
        "arn:aws:ec2:{{REGION}}:*:volume/*",
        "arn:aws:ec2:{{REGION}}:*:network-interface/*",
        "arn:aws:ec2:{{REGION}}:*:launch-template/*",
        "arn:aws:ec2:{{REGION}}:*:spot-instances-request/*"
      ],
      "Action": [
        "ec2:RunInstances",
        "ec2:CreateFleet",
        "ec2:CreateLaunchTemplate"
      ],
      "Condition": {
        "StringEquals": {
          "aws:RequestTag/kubernetes.io/cluster/{{CLUSTER}}": "owned",
          "aws:RequestTag/eks:eks-cluster-name": "{{CLUSTER}}"
        },
        "StringLike": {
          "aws:RequestTag/karpenter.sh/nodepool": "*"
        }
      }
    },
    {
      "Sid": "AllowScopedResourceCreationTagging",
      "Effect": "Allow",
      "Resource": [
        "arn:aws:ec2:{{REGION}}:*:fleet/*",
        "arn:aws:ec2:{{REGION}}:*:instance/*",
        "arn:aws:ec2:{{REGION}}:*:volume/*",
        "arn:aws:ec2:{{REGION}}:*:network-interface/*",
        "arn:aws:ec2:{{REGION}}:*:launch-template/*",
        "arn:aws:ec2:{{REGION}}:*:spot-instances-request/*"
      ],
      "Action": "ec2:CreateTags",
      "Condition": {
        "StringEquals": {
          "aws:RequestTag/kubernetes.io/cluster/{{CLUSTER}}": "owned",
          "aws:RequestTag/eks:eks-cluster-name": "{{CLUSTER}}",
          "ec2:CreateAction": [
            "RunInstances",
            "CreateFleet",
            "CreateLaunchTemplate"
          ]
        },
        "StringLike": {
          "aws:RequestTag/karpenter.sh/nodepool": "*"
        }
      }
    },
    {
      "Sid": "AllowScopedResourceTagging",
      "Effect": "Allow",
      "Resource": "arn:aws:ec2:{{REGION}}:*:instance/*",
      "Action": "ec2:CreateTags",
      "Condition": {
        "StringEquals": {
          "aws:ResourceTag/kubernetes.io/cluster/{{CLUSTER}}": "owned"
        },
        "StringLike": {
          "aws:ResourceTag/karpenter.sh/nodepool": "*"
        },
        "StringEqualsIfExists": {
          "aws:RequestTag/eks:eks-cluster-name": "{{CLUSTER}}"
        },
        "ForAllValues:StringEquals": {
          "aws:TagKeys": [
            "eks:eks-cluster-name",
            "karpenter.sh/nodeclaim",
            "Name"
          ]
        }
      }
    },
    {
      "Sid": "AllowScopedDeletion",
      "Effect": "Allow",
      "Resource": [
        "arn:aws:ec2:{{REGION}}:*:instance/*",
        "arn:aws:ec2:{{REGION}}:*:launch-template/*"
      ],
      "Action": [
        "ec2:TerminateInstances",
        "ec2:RebootInstances",
        "ec2:DeleteLaunchTemplate"
      ],
      "Condition": {
        "StringEquals": {
          "aws:ResourceTag/kubernetes.io/cluster/{{CLUSTER}}": "owned"
        },
        "StringLike": {
          "aws:ResourceTag/karpenter.sh/nodepool": "*"
        }
      }
    }
  ]
}`

const karpenterIamIntegrationTmpl = `{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Sid": "AllowPassingInstanceRole",
      "Effect": "Allow",
      "Resource": "arn:aws:iam::*:role/{{NODE_ROLE}}",
      "Action": "iam:PassRole",
      "Condition": {
        "StringEquals": {
          "iam:PassedToService": [
            "ec2.amazonaws.com",
            "ec2.amazonaws.com.cn"
          ]
        }
      }
    },
    {
      "Sid": "AllowScopedInstanceProfileCreationActions",
      "Effect": "Allow",
      "Resource": "arn:aws:iam::*:instance-profile/*",
      "Action": [
        "iam:CreateInstanceProfile"
      ],
      "Condition": {
        "StringEquals": {
          "aws:RequestTag/kubernetes.io/cluster/{{CLUSTER}}": "owned",
          "aws:RequestTag/eks:eks-cluster-name": "{{CLUSTER}}",
          "aws:RequestTag/topology.kubernetes.io/region": "{{REGION}}"
        },
        "StringLike": {
          "aws:RequestTag/karpenter.k8s.aws/ec2nodeclass": "*"
        }
      }
    },
    {
      "Sid": "AllowScopedInstanceProfileTagActions",
      "Effect": "Allow",
      "Resource": "arn:aws:iam::*:instance-profile/*",
      "Action": [
        "iam:TagInstanceProfile"
      ],
      "Condition": {
        "StringEquals": {
          "aws:ResourceTag/kubernetes.io/cluster/{{CLUSTER}}": "owned",
          "aws:ResourceTag/topology.kubernetes.io/region": "{{REGION}}",
          "aws:RequestTag/kubernetes.io/cluster/{{CLUSTER}}": "owned",
          "aws:RequestTag/eks:eks-cluster-name": "{{CLUSTER}}",
          "aws:RequestTag/topology.kubernetes.io/region": "{{REGION}}"
        },
        "StringLike": {
          "aws:ResourceTag/karpenter.k8s.aws/ec2nodeclass": "*",
          "aws:RequestTag/karpenter.k8s.aws/ec2nodeclass": "*"
        }
      }
    },
    {
      "Sid": "AllowScopedInstanceProfileActions",
      "Effect": "Allow",
      "Resource": "arn:aws:iam::*:instance-profile/*",
      "Action": [
        "iam:AddRoleToInstanceProfile",
        "iam:RemoveRoleFromInstanceProfile",
        "iam:DeleteInstanceProfile"
      ],
      "Condition": {
        "StringEquals": {
          "aws:ResourceTag/kubernetes.io/cluster/{{CLUSTER}}": "owned",
          "aws:ResourceTag/topology.kubernetes.io/region": "{{REGION}}"
        },
        "StringLike": {
          "aws:ResourceTag/karpenter.k8s.aws/ec2nodeclass": "*"
        }
      }
    }
  ]
}`

const karpenterEksIntegrationTmpl = `{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Sid": "AllowAPIServerEndpointDiscovery",
      "Effect": "Allow",
      "Resource": "arn:aws:eks:{{REGION}}:*:cluster/{{CLUSTER}}",
      "Action": "eks:DescribeCluster"
    }
  ]
}`

const karpenterInterruptionTmpl = `{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Sid": "AllowInterruptionQueueActions",
      "Effect": "Allow",
      "Resource": "arn:aws:sqs:{{REGION}}:*:{{QUEUE}}",
      "Action": [
        "sqs:DeleteMessage",
        "sqs:GetQueueUrl",
        "sqs:ReceiveMessage"
      ]
    }
  ]
}`

const karpenterResourceDiscoveryTmpl = `{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Sid": "AllowRegionalReadActions",
      "Effect": "Allow",
      "Resource": "*",
      "Action": [
        "ec2:DescribeCapacityReservations",
        "ec2:DescribeImages",
        "ec2:DescribeInstances",
        "ec2:DescribeInstanceStatus",
        "ec2:DescribeInstanceTypeOfferings",
        "ec2:DescribeInstanceTypes",
        "ec2:DescribeLaunchTemplates",
        "ec2:DescribePlacementGroups",
        "ec2:DescribeSecurityGroups",
        "ec2:DescribeSpotPriceHistory",
        "ec2:DescribeSubnets"
      ],
      "Condition": {
        "StringEquals": {
          "aws:RequestedRegion": "{{REGION}}"
        }
      }
    },
    {
      "Sid": "AllowSSMReadActions",
      "Effect": "Allow",
      "Resource": "arn:aws:ssm:{{REGION}}::parameter/aws/service/*",
      "Action": "ssm:GetParameter"
    },
    {
      "Sid": "AllowPricingReadActions",
      "Effect": "Allow",
      "Resource": "*",
      "Action": "pricing:GetProducts"
    },
    {
      "Sid": "AllowUnscopedInstanceProfileListAction",
      "Effect": "Allow",
      "Resource": "*",
      "Action": "iam:ListInstanceProfiles"
    },
    {
      "Sid": "AllowInstanceProfileReadActions",
      "Effect": "Allow",
      "Resource": "arn:aws:iam::*:instance-profile/*",
      "Action": "iam:GetInstanceProfile"
    }
  ]
}`

type karpenterPolicy struct{ Suffix, Document string }

// karpenterControllerPolicies renders the controller's inline policies, minified to stay under IAM's
// inline-policy size limit.
func karpenterControllerPolicies(clusterName, region, nodeRoleName, queueName string) ([]karpenterPolicy, error) {
	repl := strings.NewReplacer("{{CLUSTER}}", clusterName, "{{REGION}}", region, "{{NODE_ROLE}}", nodeRoleName, "{{QUEUE}}", queueName)
	templates := []karpenterPolicy{
		{"node-lifecycle", karpenterNodeLifecycleTmpl},
		{"iam-integration", karpenterIamIntegrationTmpl},
		{"eks-integration", karpenterEksIntegrationTmpl},
		{"interruption", karpenterInterruptionTmpl},
		{"resource-discovery", karpenterResourceDiscoveryTmpl},
	}
	out := make([]karpenterPolicy, 0, len(templates))
	for _, t := range templates {
		var buf bytes.Buffer
		if err := json.Compact(&buf, []byte(repl.Replace(t.Document))); err != nil {
			return nil, fmt.Errorf("karpenter policy %s: %w", t.Suffix, err)
		}
		out = append(out, karpenterPolicy{Suffix: t.Suffix, Document: buf.String()})
	}
	return out, nil
}
