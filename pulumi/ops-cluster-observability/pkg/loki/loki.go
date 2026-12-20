// Package loki creates Loki's log storage (chunks and ruler buckets) and the Pod Identity role that
// reads and writes them; it lives in this project so logs survive cluster destroy/recreate.
package loki

import (
	"encoding/json"
	"fmt"

	"github.com/adammertz/gitops-infra/pulumi/ops-cluster-observability/pkg/tags"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/s3"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

type Args struct {
	// Name prefixes every resource created here; the EKS cluster is named "<Name>-cluster".
	Name string
	// AccountId is the AWS account ID; it keeps the global S3 bucket names unique.
	AccountId string
}

type Outputs struct {
	RoleArn          pulumi.StringOutput
	ChunksBucketName pulumi.StringOutput
	RulerBucketName  pulumi.StringOutput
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

// BucketName returns the deterministic name of a Loki bucket of the given kind ("chunks" or "ruler").
func BucketName(clusterName, kind, accountId string) string {
	return fmt.Sprintf("%s-loki-%s-%s", clusterName, kind, accountId)
}

func New(ctx *pulumi.Context, args Args, opts ...pulumi.ResourceOption) (*Outputs, error) {
	name := args.Name
	clusterName := fmt.Sprintf("%s-cluster", name)

	buckets := map[string]*s3.Bucket{}
	for _, kind := range []string{"chunks", "ruler"} {
		resName := fmt.Sprintf("%s-loki-%s", name, kind)
		bucket, err := s3.NewBucket(ctx, resName, &s3.BucketArgs{
			Bucket: pulumi.String(BucketName(clusterName, kind, args.AccountId)),
			Tags:   tags.Name(resName),
		}, opts...)
		if err != nil {
			return nil, err
		}
		_, err = s3.NewBucketPublicAccessBlock(ctx, resName+"-public-access-block", &s3.BucketPublicAccessBlockArgs{
			Bucket:                bucket.ID(),
			BlockPublicAcls:       pulumi.Bool(true),
			BlockPublicPolicy:     pulumi.Bool(true),
			IgnorePublicAcls:      pulumi.Bool(true),
			RestrictPublicBuckets: pulumi.Bool(true),
		}, opts...)
		if err != nil {
			return nil, err
		}
		buckets[kind] = bucket
	}

	trust, err := podIdentityTrustPolicy()
	if err != nil {
		return nil, err
	}
	role, err := iam.NewRole(ctx, fmt.Sprintf("%s-loki-role", name), &iam.RoleArgs{
		AssumeRolePolicy: pulumi.String(trust),
		Tags:             tags.Name(fmt.Sprintf("%s-loki-role", name)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	chunks := BucketName(clusterName, "chunks", args.AccountId)
	ruler := BucketName(clusterName, "ruler", args.AccountId)
	doc, err := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []any{
			map[string]any{
				"Effect":   "Allow",
				"Action":   []string{"s3:ListBucket"},
				"Resource": []string{"arn:aws:s3:::" + chunks, "arn:aws:s3:::" + ruler},
			},
			map[string]any{
				"Effect":   "Allow",
				"Action":   []string{"s3:GetObject", "s3:PutObject", "s3:DeleteObject"},
				"Resource": []string{"arn:aws:s3:::" + chunks + "/*", "arn:aws:s3:::" + ruler + "/*"},
			},
		},
	})
	if err != nil {
		return nil, err
	}
	_, err = iam.NewRolePolicy(ctx, fmt.Sprintf("%s-loki-s3", name), &iam.RolePolicyArgs{
		Role:   role.ID(),
		Policy: pulumi.String(string(doc)),
	}, opts...)
	if err != nil {
		return nil, err
	}

	return &Outputs{
		RoleArn:          role.Arn,
		ChunksBucketName: buckets["chunks"].Bucket,
		RulerBucketName:  buckets["ruler"].Bucket,
	}, nil
}
