package cleanup

import (
	"context"
	"errors"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/smithy-go"
)

type fakeEC2 struct{ *fake }

// A terminated server stays listed, and terminating it again is no error.
func (f fakeEC2) TerminateInstances(_ context.Context, in *ec2.TerminateInstancesInput, _ ...func(*ec2.Options)) (*ec2.TerminateInstancesOutput, error) {
	id := in.InstanceIds[0]
	was := ec2types.InstanceStateNameRunning
	if t := f.find("ec2:instance", id); t == nil {
		was = ec2types.InstanceStateNameTerminated
	} else if t.deleting > 0 {
		was = ec2types.InstanceStateNameShuttingDown
	} else if err := f.remove("TerminateInstances", "ec2:instance", id); err != nil {
		return nil, err
	}
	return &ec2.TerminateInstancesOutput{TerminatingInstances: []ec2types.InstanceStateChange{
		{PreviousState: &ec2types.InstanceState{Name: was}},
	}}, nil
}

// A rule's group is the first thing that it uses, and a rule that goes out says
// so in its name.
func (f fakeEC2) DescribeSecurityGroupRules(_ context.Context, in *ec2.DescribeSecurityGroupRulesInput, _ ...func(*ec2.Options)) (*ec2.DescribeSecurityGroupRulesOutput, error) {
	t := f.find("ec2:security-group-rule", in.SecurityGroupRuleIds[0])
	if t == nil {
		return nil, apiError("InvalidSecurityGroupRuleId.NotFound")
	}
	return &ec2.DescribeSecurityGroupRulesOutput{SecurityGroupRules: []ec2types.SecurityGroupRule{{
		GroupId:  aws.String("sg-of-the-rule"),
		IsEgress: aws.Bool(strings.HasSuffix(t.arn, "-out")),
	}}}, nil
}

func (f fakeEC2) RevokeSecurityGroupIngress(_ context.Context, in *ec2.RevokeSecurityGroupIngressInput, _ ...func(*ec2.Options)) (*ec2.RevokeSecurityGroupIngressOutput, error) {
	id := in.SecurityGroupRuleIds[0]
	if strings.HasSuffix(id, "-out") {
		return nil, apiError("InvalidPermission.Malformed")
	}
	return &ec2.RevokeSecurityGroupIngressOutput{}, f.remove("RevokeSecurityGroupIngress", "ec2:security-group-rule", id)
}

func (f fakeEC2) RevokeSecurityGroupEgress(_ context.Context, in *ec2.RevokeSecurityGroupEgressInput, _ ...func(*ec2.Options)) (*ec2.RevokeSecurityGroupEgressOutput, error) {
	id := in.SecurityGroupRuleIds[0]
	if !strings.HasSuffix(id, "-out") {
		return nil, apiError("InvalidPermission.Malformed")
	}
	return &ec2.RevokeSecurityGroupEgressOutput{}, f.remove("RevokeSecurityGroupEgress", "ec2:security-group-rule", id)
}

func (f fakeEC2) DeleteVpcEndpoints(_ context.Context, in *ec2.DeleteVpcEndpointsInput, _ ...func(*ec2.Options)) (*ec2.DeleteVpcEndpointsOutput, error) {
	out := &ec2.DeleteVpcEndpointsOutput{}
	if err := f.remove("DeleteVpcEndpoints", "ec2:vpc-endpoint", in.VpcEndpointIds[0]); err != nil {
		var api smithy.APIError
		errors.As(err, &api)
		out.Unsuccessful = []ec2types.UnsuccessfulItem{{Error: &ec2types.UnsuccessfulItemError{Code: aws.String(api.ErrorCode())}}}
	}
	return out, nil
}

// A gateway is attached to the first thing that it uses.
func (f fakeEC2) DescribeInternetGateways(_ context.Context, in *ec2.DescribeInternetGatewaysInput, _ ...func(*ec2.Options)) (*ec2.DescribeInternetGatewaysOutput, error) {
	t := f.find("ec2:internet-gateway", in.InternetGatewayIds[0])
	if t == nil {
		return nil, apiError("InvalidInternetGatewayID.NotFound")
	}
	g := ec2types.InternetGateway{}
	if len(t.uses) > 0 {
		g.Attachments = []ec2types.InternetGatewayAttachment{{VpcId: aws.String(t.uses[0].name())}}
	}
	return &ec2.DescribeInternetGatewaysOutput{InternetGateways: []ec2types.InternetGateway{g}}, nil
}

// A network stays in use by its gateway until the gateway is detached.
func (f fakeEC2) DetachInternetGateway(_ context.Context, in *ec2.DetachInternetGatewayInput, _ ...func(*ec2.Options)) (*ec2.DetachInternetGatewayOutput, error) {
	f.find("ec2:internet-gateway", aws.ToString(in.InternetGatewayId)).uses = nil
	return &ec2.DetachInternetGatewayOutput{}, nil
}

func (f fakeEC2) DeleteNetworkInterface(_ context.Context, in *ec2.DeleteNetworkInterfaceInput, _ ...func(*ec2.Options)) (*ec2.DeleteNetworkInterfaceOutput, error) {
	return &ec2.DeleteNetworkInterfaceOutput{}, f.remove("DeleteNetworkInterface", "ec2:network-interface", aws.ToString(in.NetworkInterfaceId))
}

func (f fakeEC2) DeleteVolume(_ context.Context, in *ec2.DeleteVolumeInput, _ ...func(*ec2.Options)) (*ec2.DeleteVolumeOutput, error) {
	return &ec2.DeleteVolumeOutput{}, f.remove("DeleteVolume", "ec2:volume", aws.ToString(in.VolumeId))
}

func (f fakeEC2) DeleteSecurityGroup(_ context.Context, in *ec2.DeleteSecurityGroupInput, _ ...func(*ec2.Options)) (*ec2.DeleteSecurityGroupOutput, error) {
	return &ec2.DeleteSecurityGroupOutput{}, f.remove("DeleteSecurityGroup", "ec2:security-group", aws.ToString(in.GroupId))
}

func (f fakeEC2) DeleteInternetGateway(_ context.Context, in *ec2.DeleteInternetGatewayInput, _ ...func(*ec2.Options)) (*ec2.DeleteInternetGatewayOutput, error) {
	return &ec2.DeleteInternetGatewayOutput{}, f.remove("DeleteInternetGateway", "ec2:internet-gateway", aws.ToString(in.InternetGatewayId))
}

func (f fakeEC2) DeleteSubnet(_ context.Context, in *ec2.DeleteSubnetInput, _ ...func(*ec2.Options)) (*ec2.DeleteSubnetOutput, error) {
	return &ec2.DeleteSubnetOutput{}, f.remove("DeleteSubnet", "ec2:subnet", aws.ToString(in.SubnetId))
}

func (f fakeEC2) DeleteRouteTable(_ context.Context, in *ec2.DeleteRouteTableInput, _ ...func(*ec2.Options)) (*ec2.DeleteRouteTableOutput, error) {
	return &ec2.DeleteRouteTableOutput{}, f.remove("DeleteRouteTable", "ec2:route-table", aws.ToString(in.RouteTableId))
}

func (f fakeEC2) DeleteVpc(_ context.Context, in *ec2.DeleteVpcInput, _ ...func(*ec2.Options)) (*ec2.DeleteVpcOutput, error) {
	return &ec2.DeleteVpcOutput{}, f.remove("DeleteVpc", "ec2:vpc", aws.ToString(in.VpcId))
}
