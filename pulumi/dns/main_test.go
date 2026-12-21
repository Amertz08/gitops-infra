package main

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

const (
	zoneType     = "aws:route53/zone:Zone"
	stackRefType = "pulumi:pulumi:StackReference"
)

type recordingMocks struct {
	mu        sync.Mutex
	resources []pulumi.MockResourceArgs
	env       string
}

func (m *recordingMocks) NewResource(args pulumi.MockResourceArgs) (string, resource.PropertyMap, error) {
	m.mu.Lock()
	m.resources = append(m.resources, args)
	m.mu.Unlock()
	outs := args.Inputs.Copy()
	switch args.TypeToken {
	case stackRefType:
		vpc := m.env + "-vpc_id"
		if args.Name == "ops-networking-stack" {
			vpc = "ops-vpc_id"
		}
		outs = resource.PropertyMap{"outputs": resource.NewObjectProperty(resource.PropertyMap{
			"vpcId": resource.NewStringProperty(vpc),
		})}
	case zoneType:
		outs["zoneId"] = resource.NewStringProperty("Z" + args.Name)
	}
	return args.Name + "_id", outs, nil
}

func (m *recordingMocks) Call(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
	return args.Args, nil
}

func runEnv(t *testing.T, env string, cfg map[string]string) ([]pulumi.MockResourceArgs, error) {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PULUMI_CONFIG", string(raw))
	m := &recordingMocks{env: env}
	err = pulumi.RunErr(program, pulumi.WithMocks("dns", env, m))
	return m.resources, err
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

func vpcIds(t *testing.T, z pulumi.MockResourceArgs) []string {
	t.Helper()
	var ids []string
	for _, v := range z.Inputs["vpcs"].ArrayValue() {
		ids = append(ids, v.ObjectValue()["vpcId"].StringValue())
	}
	sort.Strings(ids)
	return ids
}

func zoneNamed(t *testing.T, rs []pulumi.MockResourceArgs, name string) pulumi.MockResourceArgs {
	t.Helper()
	for _, z := range ofType(rs, zoneType) {
		if z.Inputs["name"].StringValue() == name {
			return z
		}
	}
	t.Fatalf("no zone named %q", name)
	return pulumi.MockResourceArgs{}
}

func checkPublicZone(t *testing.T, rs []pulumi.MockResourceArgs, env string) {
	t.Helper()
	z := zoneNamed(t, rs, env+".adammertz.com")
	if z.Inputs.HasValue("vpcs") && len(z.Inputs["vpcs"].ArrayValue()) != 0 {
		t.Errorf("public zone has VPCs: %v", z.Inputs["vpcs"])
	}
	if got := z.Inputs["tags"].ObjectValue()["Name"].StringValue(); got != env+"-public-zone" {
		t.Errorf("public Name tag = %q", got)
	}
}

func checkZone(t *testing.T, rs []pulumi.MockResourceArgs, env string, wantVpcs, wantRefs []string) {
	t.Helper()
	if n := len(ofType(rs, zoneType)); n != 2 {
		t.Fatalf("want 2 zones, got %d", n)
	}
	z := zoneNamed(t, rs, env+".internal")
	if got := vpcIds(t, z); !reflect.DeepEqual(got, wantVpcs) {
		t.Errorf("vpcs = %v, want %v", got, wantVpcs)
	}
	if got := z.Inputs["tags"].ObjectValue()["Name"].StringValue(); got != env+"-internal-zone" {
		t.Errorf("Name tag = %q", got)
	}
	var refs []string
	for _, r := range ofType(rs, stackRefType) {
		refs = append(refs, r.Name)
	}
	sort.Strings(refs)
	if !reflect.DeepEqual(refs, wantRefs) {
		t.Errorf("stack references = %v, want %v", refs, wantRefs)
	}
}

func TestOpsZone(t *testing.T) {
	rs, err := runEnv(t, "ops", map[string]string{
		"aws:region":             "us-east-1",
		"dns:networkingStackRef": "org/networking/ops",
	})
	if err != nil {
		t.Fatal(err)
	}
	checkZone(t, rs, "ops", []string{"ops-vpc_id"}, []string{"networking-stack"})
	checkPublicZone(t, rs, "ops")
}

func TestSpokeZones(t *testing.T) {
	for _, env := range []string{"qa", "prod"} {
		t.Run(env, func(t *testing.T) {
			rs, err := runEnv(t, env, map[string]string{
				"aws:region":                "us-east-1",
				"dns:networkingStackRef":    "org/networking/" + env,
				"dns:opsNetworkingStackRef": "org/networking/ops",
			})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{env + "-vpc_id", "ops-vpc_id"}
			sort.Strings(want)
			checkZone(t, rs, env, want, []string{"networking-stack", "ops-networking-stack"})
			checkPublicZone(t, rs, env)
		})
	}
}

func TestRejectsUnknownStack(t *testing.T) {
	_, err := runEnv(t, "dev", map[string]string{"aws:region": "us-east-1"})
	if err == nil || !strings.Contains(err.Error(), "unknown stack: dev") {
		t.Fatalf("want unknown stack error, got %v", err)
	}
}
