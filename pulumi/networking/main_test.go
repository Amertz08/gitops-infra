package main

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

const (
	tgwType      = "aws:ec2transitgateway/transitGateway:TransitGateway"
	tgwRtType    = "aws:ec2transitgateway/routeTable:RouteTable"
	attachType   = "aws:ec2transitgateway/vpcAttachment:VpcAttachment"
	assocType    = "aws:ec2transitgateway/routeTableAssociation:RouteTableAssociation"
	propType     = "aws:ec2transitgateway/routeTablePropagation:RouteTablePropagation"
	vpcRouteType = "aws:ec2/route:Route"

	clusterType           = "aws:eks/cluster:Cluster"
	addonType             = "aws:eks/addon:Addon"
	capabilityType        = "aws:eks/capability:Capability"
	accessEntryType       = "aws:eks/accessEntry:AccessEntry"
	accessPolicyAssocType = "aws:eks/accessPolicyAssociation:AccessPolicyAssociation"
	sgIngressType         = "aws:vpc/securityGroupIngressRule:SecurityGroupIngressRule"
	nlbType               = "aws:lb/loadBalancer:LoadBalancer"
	tgType                = "aws:lb/targetGroup:TargetGroup"
	listenerType          = "aws:lb/listener:Listener"
	podIdentityType       = "aws:eks/podIdentityAssociation:PodIdentityAssociation"

	opsCapabilityRoleArn = "arn:aws:iam::111122223333:role/ops-argocd-capability-role"
	clusterAdminPolicy   = "arn:aws:eks::aws:cluster-access-policy/AmazonEKSClusterAdminPolicy"
)

type recordingMocks struct {
	mu         sync.Mutex
	resources  []pulumi.MockResourceArgs
	opsOutputs resource.PropertyMap
}

func (m *recordingMocks) NewResource(args pulumi.MockResourceArgs) (string, resource.PropertyMap, error) {
	m.mu.Lock()
	m.resources = append(m.resources, args)
	m.mu.Unlock()
	outs := args.Inputs.Copy()
	switch args.TypeToken {
	case "pulumi:pulumi:StackReference":
		outs = resource.PropertyMap{"outputs": resource.NewObjectProperty(m.opsOutputs)}
	case "aws:eks/cluster:Cluster":
		outs["arn"] = resource.NewStringProperty("arn:aws:eks:us-east-1:111122223333:cluster/" + outs["name"].StringValue())
		outs["endpoint"] = resource.NewStringProperty("https://example.eks")
		outs["certificateAuthority"] = resource.NewObjectProperty(resource.PropertyMap{
			"data": resource.NewStringProperty("Y2E="),
		})
		outs["identities"] = resource.NewArrayProperty([]resource.PropertyValue{
			resource.NewObjectProperty(resource.PropertyMap{
				"oidcs": resource.NewArrayProperty([]resource.PropertyValue{
					resource.NewObjectProperty(resource.PropertyMap{
						"issuer": resource.NewStringProperty("https://oidc.example"),
					}),
				}),
			}),
		})
	}
	return args.Name + "_id", outs, nil
}

func (m *recordingMocks) Call(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
	return args.Args, nil
}

func stackConfig(octet string) map[string]string {
	return map[string]string{
		"aws:region":                      "us-east-1",
		"networking:availabilityZones":    `["us-east-1a","us-east-1b"]`,
		"networking:vpcCidr":              "10." + octet + ".0.0/16",
		"networking:publicSubnetCidrs":    `["10.` + octet + `.128.0/24","10.` + octet + `.129.0/24"]`,
		"networking:privateSubnetCidrs":   `["10.` + octet + `.0.0/20","10.` + octet + `.16.0/20"]`,
		"networking:eksInstanceType":      "m5.large",
		"networking:eksNodeCount":         "2",
		"networking:vpnClientCidr":        "172.16.0.0/22",
		"networking:opsStackRef":          "org/networking/ops",
		"networking:argocdIdcInstanceArn": "arn:aws:sso:::instance/ssoins-72232d93522832a8",
		"networking:argocdIdcRegion":      "us-east-1",
		"networking:argocdAdminGroupId":   "d4980448-70e1-70f7-be68-c0ba71b75f2f",
		"networking:natGatewayCount":      "2",
		"networking:tgwSubnetCidrs":       `["10.` + octet + `.130.0/28","10.` + octet + `.130.16/28"]`,
		"networking:spokeVpcCidrs":        `["10.1.0.0/16","10.2.0.0/16"]`,
	}
}

func opsStackOutputs() resource.PropertyMap {
	return resource.NewPropertyMapFromMap(map[string]interface{}{
		"vpcCidr":                 "10.0.0.0/16",
		"transitGatewayId":        "main-tgw_id",
		"tgwHubRouteTableId":      "tgw-hub-rt_id",
		"tgwSpokeRouteTableId":    "tgw-spoke-rt_id",
		"argocdCapabilityRoleArn": opsCapabilityRoleArn,
	})
}

func objectOf(t *testing.T, v resource.PropertyValue) resource.PropertyMap {
	t.Helper()
	if !v.IsObject() {
		t.Fatalf("want object, got %v", v)
	}
	return v.ObjectValue()
}

func runStack(t *testing.T, stack string, opsOutputs resource.PropertyMap, program pulumi.RunFunc) []pulumi.MockResourceArgs {
	t.Helper()
	octet := map[string]string{"ops": "0", "qa": "1", "prod": "2"}[stack]
	raw, err := json.Marshal(stackConfig(octet))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PULUMI_CONFIG", string(raw))
	m := &recordingMocks{opsOutputs: opsOutputs}
	if err := pulumi.RunErr(program, pulumi.WithMocks("networking", stack, m)); err != nil {
		t.Fatalf("%s stack: %v", stack, err)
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

func input(r pulumi.MockResourceArgs, key string) resource.PropertyValue {
	return r.Inputs[resource.PropertyKey(key)]
}

// assertOnlyLink fails unless rs holds exactly one link from attachment to routeTable.
func assertOnlyLink(t *testing.T, kind string, rs []pulumi.MockResourceArgs, attachment, routeTable string) {
	t.Helper()
	if len(rs) != 1 {
		t.Fatalf("want exactly 1 %s, got %d", kind, len(rs))
	}
	if got := input(rs[0], "transitGatewayAttachmentId").StringValue(); got != attachment {
		t.Errorf("%s attachment = %q, want %q", kind, got, attachment)
	}
	if got := input(rs[0], "transitGatewayRouteTableId").StringValue(); got != routeTable {
		t.Errorf("%s route table = %q, want %q", kind, got, routeTable)
	}
}

func assertNoDefaultRouteTable(t *testing.T, rs []pulumi.MockResourceArgs) {
	t.Helper()
	atts := ofType(rs, attachType)
	if len(atts) != 1 {
		t.Fatalf("want 1 VPC attachment, got %d", len(atts))
	}
	for _, k := range []string{"transitGatewayDefaultRouteTableAssociation", "transitGatewayDefaultRouteTablePropagation"} {
		if v := input(atts[0], k); !v.IsBool() || v.BoolValue() {
			t.Errorf("attachment %s = %v, want false", k, v)
		}
	}
}

func TestOpsHubRouting(t *testing.T) {
	rs := runStack(t, "ops", nil, deployOps)

	tgws := ofType(rs, tgwType)
	if len(tgws) != 1 {
		t.Fatalf("want 1 transit gateway, got %d", len(tgws))
	}
	for _, k := range []string{"defaultRouteTableAssociation", "defaultRouteTablePropagation"} {
		if got := input(tgws[0], k).StringValue(); got != "disable" {
			t.Errorf("transit gateway %s = %q, want disable", k, got)
		}
	}
	names := map[string]bool{}
	for _, r := range ofType(rs, tgwRtType) {
		names[r.Name] = true
	}
	if len(names) != 2 || !names["tgw-hub-rt"] || !names["tgw-spoke-rt"] {
		t.Errorf("TGW route tables = %v, want tgw-hub-rt and tgw-spoke-rt", names)
	}
	assertNoDefaultRouteTable(t, rs)
	assertOnlyLink(t, "association", ofType(rs, assocType), "ops-tgw-attach_id", "tgw-hub-rt_id")
	assertOnlyLink(t, "propagation", ofType(rs, propType), "ops-tgw-attach_id", "tgw-spoke-rt_id")
}

func TestSpokesCannotReachEachOther(t *testing.T) {
	opsOutputs := opsStackOutputs()
	for _, tc := range []struct{ stack, otherSpokeCidr string }{
		{"qa", "10.2.0.0/16"},
		{"prod", "10.1.0.0/16"},
	} {
		t.Run(tc.stack, func(t *testing.T) {
			rs := runStack(t, tc.stack, opsOutputs, deploySpoke)
			attachment := tc.stack + "-tgw-attach_id"

			assertNoDefaultRouteTable(t, rs)
			assertOnlyLink(t, "association", ofType(rs, assocType), attachment, "tgw-spoke-rt_id")
			assertOnlyLink(t, "propagation", ofType(rs, propType), attachment, "tgw-hub-rt_id")

			// Spokes route only to ops; VPN clients are SNAT'd inside ops so they need no route.
			got := map[string]int{}
			for _, r := range ofType(rs, vpcRouteType) {
				if v, ok := r.Inputs["transitGatewayId"]; ok && v.IsString() {
					got[input(r, "destinationCidrBlock").StringValue()]++
				}
			}
			if len(got) != 1 || got["10.0.0.0/16"] != 2 {
				t.Errorf("TGW-bound VPC routes = %v, want only 10.0.0.0/16 on 2 route tables", got)
			}
			if got[tc.otherSpokeCidr] != 0 {
				t.Errorf("%s routes %s to the TGW", tc.stack, tc.otherSpokeCidr)
			}
		})
	}
}

func TestClusterIsPrivateWithPodIdentity(t *testing.T) {
	cases := []struct {
		stack      string
		outputs    resource.PropertyMap
		name, role string
	}{
		{"ops", nil, "ops", "ops"},
		{"qa", opsStackOutputs(), "qa-apps", "apps"},
		{"prod", opsStackOutputs(), "prod-apps", "apps"},
	}
	for _, tc := range cases {
		t.Run(tc.stack, func(t *testing.T) {
			var rs []pulumi.MockResourceArgs
			if tc.stack == "ops" {
				rs = runStack(t, "ops", nil, deployOps)
			} else {
				rs = runStack(t, tc.stack, tc.outputs, deploySpoke)
			}

			clusters := ofType(rs, clusterType)
			if len(clusters) != 1 {
				t.Fatalf("want 1 cluster, got %d", len(clusters))
			}
			if got := input(clusters[0], "name").StringValue(); got != tc.name {
				t.Errorf("cluster name = %q, want %q", got, tc.name)
			}
			if got := objectOf(t, input(clusters[0], "tags"))["ClusterRole"].StringValue(); got != tc.role {
				t.Errorf("ClusterRole tag = %q, want %q", got, tc.role)
			}
			vpcCfg := objectOf(t, input(clusters[0], "vpcConfig"))
			if vpcCfg["endpointPublicAccess"].BoolValue() {
				t.Errorf("endpointPublicAccess = true, want false")
			}
			if !vpcCfg["endpointPrivateAccess"].BoolValue() {
				t.Errorf("endpointPrivateAccess = false, want true")
			}
			access := objectOf(t, input(clusters[0], "accessConfig"))
			if got := access["authenticationMode"].StringValue(); got != "API_AND_CONFIG_MAP" {
				t.Errorf("authenticationMode = %q, want API_AND_CONFIG_MAP", got)
			}

			addons := ofType(rs, addonType)
			if len(addons) != 1 {
				t.Fatalf("want 1 addon, got %d", len(addons))
			}
			if got := input(addons[0], "addonName").StringValue(); got != "eks-pod-identity-agent" {
				t.Errorf("addonName = %q, want eks-pod-identity-agent", got)
			}

			rules := withPrefix(ofType(rs, sgIngressType), tc.name+"-api-ingress-")
			if len(rules) != 1 {
				t.Fatalf("want 1 API SG ingress rule, got %d", len(rules))
			}
			if got := input(rules[0], "cidrIpv4").StringValue(); got != "10.0.0.0/16" {
				t.Errorf("cidrIpv4 = %q, want 10.0.0.0/16", got)
			}
			if from, to := input(rules[0], "fromPort").NumberValue(), input(rules[0], "toPort").NumberValue(); from != 443 || to != 443 {
				t.Errorf("ports = %v-%v, want 443-443", from, to)
			}
		})
	}
}

func withPrefix(rs []pulumi.MockResourceArgs, prefix string) []pulumi.MockResourceArgs {
	var out []pulumi.MockResourceArgs
	for _, r := range rs {
		if strings.HasPrefix(r.Name, prefix) {
			out = append(out, r)
		}
	}
	return out
}

func cidrSet(rs []pulumi.MockResourceArgs) map[string]bool {
	out := map[string]bool{}
	for _, r := range rs {
		out[input(r, "cidrIpv4").StringValue()] = true
	}
	return out
}

func sameSet(got map[string]bool, want ...string) bool {
	if len(got) != len(want) {
		return false
	}
	for _, w := range want {
		if !got[w] {
			return false
		}
	}
	return true
}

func TestEachClusterHasPublicAndInternalNlb(t *testing.T) {
	cases := []struct {
		stack, name   string
		outputs       resource.PropertyMap
		program       pulumi.RunFunc
		internalCidrs []string
	}{
		{"ops", "ops", nil, deployOps, []string{"10.0.0.0/16", "10.1.0.0/16", "10.2.0.0/16"}},
		{"qa", "qa-apps", opsStackOutputs(), deploySpoke, []string{"10.1.0.0/16", "10.0.0.0/16"}},
		{"prod", "prod-apps", opsStackOutputs(), deploySpoke, []string{"10.2.0.0/16", "10.0.0.0/16"}},
	}
	for _, tc := range cases {
		t.Run(tc.stack, func(t *testing.T) {
			rs := runStack(t, tc.stack, tc.outputs, tc.program)

			nlbs := ofType(rs, nlbType)
			if len(nlbs) != 2 {
				t.Fatalf("want 2 NLBs, got %d", len(nlbs))
			}
			byName := map[string]pulumi.MockResourceArgs{}
			for _, r := range nlbs {
				byName[r.Name] = r
			}
			for _, want := range []struct {
				scheme, subnetKind string
				internal           bool
			}{
				{"pub", "public", false},
				{"int", "private", true},
			} {
				r, ok := byName[tc.name+"-"+want.scheme+"-nlb"]
				if !ok {
					t.Fatalf("missing NLB %s-%s-nlb in %v", tc.name, want.scheme, byName)
				}
				if got := input(r, "loadBalancerType").StringValue(); got != "network" {
					t.Errorf("%s loadBalancerType = %q, want network", r.Name, got)
				}
				if got := input(r, "internal").BoolValue(); got != want.internal {
					t.Errorf("%s internal = %v, want %v", r.Name, got, want.internal)
				}
				var subnets []string
				for _, v := range input(r, "subnets").ArrayValue() {
					subnets = append(subnets, v.StringValue())
				}
				wantSubnets := []string{
					tc.stack + "-" + want.subnetKind + "-subnet-0_id",
					tc.stack + "-" + want.subnetKind + "-subnet-1_id",
				}
				if strings.Join(subnets, ",") != strings.Join(wantSubnets, ",") {
					t.Errorf("%s subnets = %v, want %v", r.Name, subnets, wantSubnets)
				}
			}

			tgs := ofType(rs, tgType)
			if len(tgs) != 4 {
				t.Fatalf("want 4 target groups, got %d", len(tgs))
			}
			tgPorts := map[string]float64{}
			for _, r := range tgs {
				tgPorts[r.Name] = input(r, "port").NumberValue()
				if got := input(r, "targetType").StringValue(); got != "ip" {
					t.Errorf("%s targetType = %q, want ip", r.Name, got)
				}
				if got := input(r, "protocol").StringValue(); got != "TCP" {
					t.Errorf("%s protocol = %q, want TCP", r.Name, got)
				}
				if got := input(r, "preserveClientIp").StringValue(); got != "false" {
					t.Errorf("%s preserveClientIp = %q, want false", r.Name, got)
				}
			}
			for _, s := range []string{"pub", "int"} {
				if tgPorts[tc.name+"-"+s+"-http"] != 10080 || tgPorts[tc.name+"-"+s+"-https"] != 10443 {
					t.Errorf("%s target group ports = %v, want http 10080 and https 10443", s, tgPorts)
				}
			}

			listeners := ofType(rs, listenerType)
			if len(listeners) != 4 {
				t.Fatalf("want 4 listeners, got %d", len(listeners))
			}
			listenerPorts := map[string]float64{}
			for _, r := range listeners {
				listenerPorts[r.Name] = input(r, "port").NumberValue()
			}
			for _, s := range []string{"pub", "int"} {
				for _, l := range []struct {
					suffix string
					port   float64
				}{{"80", 80}, {"443", 443}} {
					name := tc.name + "-" + s + "-" + l.suffix
					if listenerPorts[name] != l.port {
						t.Errorf("listener %s port = %v, want %v (all: %v)", name, listenerPorts[name], l.port, listenerPorts)
					}
				}
			}

			ingress := ofType(rs, sgIngressType)
			if got := cidrSet(withPrefix(ingress, tc.name+"-int-nlb-in-")); !sameSet(got, tc.internalCidrs...) {
				t.Errorf("internal NLB CIDRs = %v, want %v", got, tc.internalCidrs)
			}
			if got := cidrSet(withPrefix(ingress, tc.name+"-pub-nlb-in-")); !sameSet(got, "0.0.0.0/0") {
				t.Errorf("public NLB CIDRs = %v, want only 0.0.0.0/0", got)
			}

			pias := ofType(rs, podIdentityType)
			if len(pias) != 1 {
				t.Fatalf("want 1 pod identity association, got %d", len(pias))
			}
			if got := input(pias[0], "namespace").StringValue(); got != "kube-system" {
				t.Errorf("namespace = %q, want kube-system", got)
			}
			if got := input(pias[0], "serviceAccount").StringValue(); got != "aws-load-balancer-controller" {
				t.Errorf("serviceAccount = %q, want aws-load-balancer-controller", got)
			}
		})
	}
}

func TestOpsArgoCdCapability(t *testing.T) {
	rs := runStack(t, "ops", nil, deployOps)

	caps := ofType(rs, capabilityType)
	if len(caps) != 1 {
		t.Fatalf("want 1 capability, got %d", len(caps))
	}
	c := caps[0]
	if got := input(c, "type").StringValue(); got != "ARGOCD" {
		t.Errorf("type = %q, want ARGOCD", got)
	}
	if got := input(c, "capabilityName").StringValue(); got != "argocd" {
		t.Errorf("capabilityName = %q, want argocd", got)
	}
	if got := input(c, "deletePropagationPolicy").StringValue(); got != "RETAIN" {
		t.Errorf("deletePropagationPolicy = %q, want RETAIN", got)
	}

	argo := objectOf(t, objectOf(t, input(c, "configuration"))["argoCd"])
	if got := argo["namespace"].StringValue(); got != "argocd" {
		t.Errorf("namespace = %q, want argocd", got)
	}
	idc := objectOf(t, argo["awsIdc"])
	if got := idc["idcInstanceArn"].StringValue(); got != "arn:aws:sso:::instance/ssoins-72232d93522832a8" {
		t.Errorf("idcInstanceArn = %q", got)
	}
	mappings := argo["rbacRoleMappings"].ArrayValue()
	if len(mappings) != 1 {
		t.Fatalf("want 1 rbac mapping, got %d", len(mappings))
	}
	m := objectOf(t, mappings[0])
	if got := m["role"].StringValue(); got != "ADMIN" {
		t.Errorf("role = %q, want ADMIN", got)
	}
	ids := m["identities"].ArrayValue()
	if len(ids) != 1 {
		t.Fatalf("want 1 identity, got %d", len(ids))
	}
	id := objectOf(t, ids[0])
	if got := id["id"].StringValue(); got != "d4980448-70e1-70f7-be68-c0ba71b75f2f" {
		t.Errorf("identity id = %q", got)
	}
	if got := id["type"].StringValue(); got != "SSO_GROUP" {
		t.Errorf("identity type = %q, want SSO_GROUP", got)
	}

	assocs := ofType(rs, accessPolicyAssocType)
	if len(assocs) != 1 {
		t.Fatalf("want 1 access policy association, got %d", len(assocs))
	}
	if got := input(assocs[0], "policyArn").StringValue(); got != clusterAdminPolicy {
		t.Errorf("policyArn = %q, want %q", got, clusterAdminPolicy)
	}
	if got := objectOf(t, input(assocs[0], "accessScope"))["type"].StringValue(); got != "cluster" {
		t.Errorf("accessScope.type = %q, want cluster", got)
	}
	if n := len(ofType(rs, accessEntryType)); n != 0 {
		t.Errorf("access entries = %d, want 0", n)
	}
}

func TestSpokesGrantArgoCdAccess(t *testing.T) {
	for _, stack := range []string{"qa", "prod"} {
		t.Run(stack, func(t *testing.T) {
			rs := runStack(t, stack, opsStackOutputs(), deploySpoke)

			if n := len(ofType(rs, capabilityType)); n != 0 {
				t.Errorf("capabilities = %d, want 0", n)
			}
			entries := ofType(rs, accessEntryType)
			if len(entries) != 1 {
				t.Fatalf("want 1 access entry, got %d", len(entries))
			}
			if got := input(entries[0], "principalArn").StringValue(); got != opsCapabilityRoleArn {
				t.Errorf("access entry principalArn = %q, want %q", got, opsCapabilityRoleArn)
			}
			assocs := ofType(rs, accessPolicyAssocType)
			if len(assocs) != 1 {
				t.Fatalf("want 1 access policy association, got %d", len(assocs))
			}
			if got := input(assocs[0], "principalArn").StringValue(); got != opsCapabilityRoleArn {
				t.Errorf("association principalArn = %q, want %q", got, opsCapabilityRoleArn)
			}
			if got := input(assocs[0], "policyArn").StringValue(); got != clusterAdminPolicy {
				t.Errorf("policyArn = %q, want %q", got, clusterAdminPolicy)
			}
		})
	}
}
