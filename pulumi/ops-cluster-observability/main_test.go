package main

import (
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

const (
	roleType       = "aws:iam/role:Role"
	rolePolicyType = "aws:iam/rolePolicy:RolePolicy"
)

type recordingMocks struct {
	mu        sync.Mutex
	resources []pulumi.MockResourceArgs
}

func (m *recordingMocks) NewResource(args pulumi.MockResourceArgs) (string, resource.PropertyMap, error) {
	m.mu.Lock()
	m.resources = append(m.resources, args)
	m.mu.Unlock()
	outs := args.Inputs.Copy()
	switch args.TypeToken {
	case "pulumi:pulumi:StackReference":
		outs = resource.PropertyMap{"outputs": resource.NewObjectProperty(resource.PropertyMap{
			"vpcId":   resource.NewStringProperty("ops-vpc_id"),
			"vpcCidr": resource.NewStringProperty("10.0.0.0/16"),
			"privateSubnetIds": resource.NewArrayProperty([]resource.PropertyValue{
				resource.NewStringProperty("ops-private-subnet-0_id"),
				resource.NewStringProperty("ops-private-subnet-1_id"),
				resource.NewStringProperty("ops-private-subnet-2_id"),
			}),
		})}
	case "random:index/randomPassword:RandomPassword":
		outs["result"] = resource.NewStringProperty("mock-db-password")
	case "aws:rds/instance:Instance":
		outs["address"] = resource.NewStringProperty("ops-grafana-db.abc123.us-east-1.rds.amazonaws.com")
	}
	return args.Name + "_id", outs, nil
}

func (m *recordingMocks) Call(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
	if args.Token == "aws:index/getCallerIdentity:getCallerIdentity" {
		return resource.PropertyMap{"accountId": resource.NewStringProperty("111122223333")}, nil
	}
	return args.Args, nil
}

func runObservability(t *testing.T) []pulumi.MockResourceArgs {
	t.Helper()
	t.Setenv("PULUMI_CONFIG", `{"aws:region":"us-east-1","ops-cluster-observability:networkingStackRef":"org/networking/ops"}`)
	m := &recordingMocks{}
	if err := pulumi.RunErr(program, pulumi.WithMocks("ops-cluster-observability", "ops", m)); err != nil {
		t.Fatalf("ops stack: %v", err)
	}
	return m.resources
}

func ofType(rs []pulumi.MockResourceArgs, token string) []pulumi.MockResourceArgs {
	var out []pulumi.MockResourceArgs
	for _, r := range rs {
		if r.TypeToken == token {
			out = append(out, r)
		}
	}
	return out
}

// assumePrincipal returns the service principal of a role's trust policy.
func assumePrincipal(t *testing.T, r pulumi.MockResourceArgs) string {
	t.Helper()
	doc := r.Inputs[resource.PropertyKey("assumeRolePolicy")].StringValue()
	var parsed struct {
		Statement []struct {
			Principal map[string]string `json:"Principal"`
		} `json:"Statement"`
	}
	if err := json.Unmarshal([]byte(doc), &parsed); err != nil {
		t.Fatalf("%s: bad trust policy: %v", r.Name, err)
	}
	if len(parsed.Statement) != 1 {
		t.Fatalf("%s: want 1 statement, got %d", r.Name, len(parsed.Statement))
	}
	return parsed.Statement[0].Principal["Service"]
}
func TestOpsLokiStorage(t *testing.T) {
	rs := runObservability(t)

	roles := ofType(rs, roleType)
	if len(roles) != 1 || roles[0].Name != "ops-loki-role" {
		t.Fatalf("want exactly the ops-loki-role role, got %d roles", len(roles))
	}
	if got := assumePrincipal(t, roles[0]); got != "pods.eks.amazonaws.com" {
		t.Errorf("ops-loki-role principal = %q, want pods.eks.amazonaws.com", got)
	}

	buckets := ofType(rs, "aws:s3/bucket:Bucket")
	if len(buckets) != 2 {
		t.Fatalf("want 2 buckets, got %d", len(buckets))
	}
	var names []string
	for _, b := range buckets {
		names = append(names, b.Inputs[resource.PropertyKey("bucket")].StringValue())
		if _, set := b.Inputs[resource.PropertyKey("forceDestroy")]; set {
			t.Errorf("%s sets forceDestroy; a non-empty log bucket must never be deleted", b.Name)
		}
	}
	sort.Strings(names)
	wantNames := []string{"ops-cluster-loki-chunks-111122223333", "ops-cluster-loki-ruler-111122223333"}
	if strings.Join(names, ",") != strings.Join(wantNames, ",") {
		t.Errorf("bucket names = %v, want %v", names, wantNames)
	}

	blocks := ofType(rs, "aws:s3/bucketPublicAccessBlock:BucketPublicAccessBlock")
	if len(blocks) != 2 {
		t.Fatalf("want 2 public access blocks, got %d", len(blocks))
	}
	for _, b := range blocks {
		for _, k := range []string{"blockPublicAcls", "blockPublicPolicy", "ignorePublicAcls", "restrictPublicBuckets"} {
			if v := b.Inputs[resource.PropertyKey(k)]; !v.IsBool() || !v.BoolValue() {
				t.Errorf("%s %s = %v, want true", b.Name, k, v)
			}
		}
	}

	var policy *pulumi.MockResourceArgs
	for _, r := range ofType(rs, rolePolicyType) {
		if r.Name == "ops-loki-s3" {
			r := r
			policy = &r
		}
	}
	if policy == nil {
		t.Fatal("missing role policy ops-loki-s3")
	}
	if got := policy.Inputs[resource.PropertyKey("role")].StringValue(); got != "ops-loki-role_id" {
		t.Errorf("ops-loki-s3 role = %q, want ops-loki-role_id", got)
	}
	var doc struct {
		Statement []struct {
			Effect   string   `json:"Effect"`
			Action   []string `json:"Action"`
			Resource []string `json:"Resource"`
		} `json:"Statement"`
	}
	if err := json.Unmarshal([]byte(policy.Inputs[resource.PropertyKey("policy")].StringValue()), &doc); err != nil {
		t.Fatalf("bad policy: %v", err)
	}
	chunks, ruler := "arn:aws:s3:::"+wantNames[0], "arn:aws:s3:::"+wantNames[1]
	want := []struct {
		actions, resources string
	}{
		{"s3:ListBucket", chunks + "," + ruler},
		{"s3:GetObject,s3:PutObject,s3:DeleteObject", chunks + "/*," + ruler + "/*"},
	}
	if len(doc.Statement) != len(want) {
		t.Fatalf("want %d statements, got %d", len(want), len(doc.Statement))
	}
	for i, w := range want {
		s := doc.Statement[i]
		if s.Effect != "Allow" || strings.Join(s.Action, ",") != w.actions || strings.Join(s.Resource, ",") != w.resources {
			t.Errorf("statement %d = %+v, want actions %s resources %s", i, s, w.actions, w.resources)
		}
	}
}

// plain unwraps a secret input value.
func plain(v resource.PropertyValue) resource.PropertyValue {
	if v.IsSecret() {
		return v.SecretValue().Element
	}
	return v
}

func TestOpsGrafanaDatabase(t *testing.T) {
	rs := runObservability(t)
	const (
		mockAddress = "ops-grafana-db.abc123.us-east-1.rds.amazonaws.com"
		sgID        = "ops-grafana-db-sg_id"
	)

	refs := ofType(rs, "pulumi:pulumi:StackReference")
	if len(refs) != 1 || refs[0].Name != "networking-stack" {
		t.Fatalf("stack references = %v, want exactly networking-stack", refs)
	}

	dbs := ofType(rs, "aws:rds/instance:Instance")
	if len(dbs) != 1 {
		t.Fatalf("want 1 RDS instance, got %d", len(dbs))
	}
	in := dbs[0].Inputs
	str := func(k string) string { return plain(in[resource.PropertyKey(k)]).StringValue() }
	for k, want := range map[string]string{
		"identifier":              "ops-grafana-db",
		"engine":                  "postgres",
		"engineVersion":           "18",
		"instanceClass":           "db.t4g.micro",
		"storageType":             "gp3",
		"dbName":                  "grafana",
		"username":                "grafana",
		"password":                "mock-db-password",
		"dbSubnetGroupName":       "ops-grafana-db",
		"finalSnapshotIdentifier": "ops-grafana-db-final",
	} {
		if got := str(k); got != want {
			t.Errorf("rds %s = %q, want %q", k, got, want)
		}
	}
	for k, want := range map[string]bool{
		"storageEncrypted":        true,
		"multiAz":                 true,
		"publiclyAccessible":      false,
		"autoMinorVersionUpgrade": true,
		"deletionProtection":      true,
		"skipFinalSnapshot":       false,
	} {
		if got := plain(in[resource.PropertyKey(k)]).BoolValue(); got != want {
			t.Errorf("rds %s = %v, want %v", k, got, want)
		}
	}
	for k, want := range map[string]float64{"allocatedStorage": 20, "backupRetentionPeriod": 7} {
		if got := plain(in[resource.PropertyKey(k)]).NumberValue(); got != want {
			t.Errorf("rds %s = %v, want %v", k, got, want)
		}
	}
	var sgs []string
	for _, v := range plain(in["vpcSecurityGroupIds"]).ArrayValue() {
		sgs = append(sgs, plain(v).StringValue())
	}
	if len(sgs) != 1 || sgs[0] != sgID {
		t.Errorf("vpcSecurityGroupIds = %v, want [%s]", sgs, sgID)
	}

	groups := ofType(rs, "aws:rds/subnetGroup:SubnetGroup")
	if len(groups) != 1 {
		t.Fatalf("want 1 subnet group, got %d", len(groups))
	}
	var subnets []string
	for _, v := range plain(groups[0].Inputs["subnetIds"]).ArrayValue() {
		subnets = append(subnets, plain(v).StringValue())
	}
	wantSubnets := []string{"ops-private-subnet-0_id", "ops-private-subnet-1_id", "ops-private-subnet-2_id"}
	if strings.Join(subnets, ",") != strings.Join(wantSubnets, ",") {
		t.Errorf("subnetIds = %v, want %v", subnets, wantSubnets)
	}

	var rule *pulumi.MockResourceArgs
	for _, r := range ofType(rs, "aws:vpc/securityGroupIngressRule:SecurityGroupIngressRule") {
		if r.Name == "ops-grafana-db-in-5432" {
			r := r
			rule = &r
		}
	}
	if rule == nil {
		t.Fatal("missing ingress rule ops-grafana-db-in-5432")
	}
	ri := rule.Inputs
	if got := plain(ri["cidrIpv4"]).StringValue(); got != "10.0.0.0/16" {
		t.Errorf("cidrIpv4 = %q", got)
	}
	if plain(ri["fromPort"]).NumberValue() != 5432 || plain(ri["toPort"]).NumberValue() != 5432 {
		t.Errorf("ports = %v-%v, want 5432-5432", ri["fromPort"], ri["toPort"])
	}
	if got := plain(ri["securityGroupId"]).StringValue(); got != sgID {
		t.Errorf("securityGroupId = %q, want %q", got, sgID)
	}

	params := ofType(rs, "aws:ssm/parameter:Parameter")
	if len(params) != 2 {
		t.Fatalf("want 2 SSM parameters, got %d", len(params))
	}
	want := map[string][3]string{ // name -> type, value key, value
		"/ops-cluster/grafana/db-host":     {"String", "insecureValue", mockAddress},
		"/ops-cluster/grafana/db-password": {"SecureString", "value", "mock-db-password"},
	}
	for _, p := range params {
		name := plain(p.Inputs["name"]).StringValue()
		w, ok := want[name]
		if !ok {
			t.Errorf("unexpected SSM parameter %q", name)
			continue
		}
		delete(want, name)
		if got := plain(p.Inputs["type"]).StringValue(); got != w[0] {
			t.Errorf("%s type = %q, want %q", name, got, w[0])
		}
		if got := plain(p.Inputs[resource.PropertyKey(w[1])]).StringValue(); got != w[2] {
			t.Errorf("%s %s = %q, want %q", name, w[1], got, w[2])
		}
	}
	for name := range want {
		t.Errorf("missing SSM parameter %q", name)
	}
}
