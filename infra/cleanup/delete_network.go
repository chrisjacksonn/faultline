package cleanup

import (
	"context"
	"errors"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

func init() {
	for name, k := range map[string]kind{
		"ec2:instance": {orderServers, func(c *clients, ctx context.Context, r resource) error {
			out, err := c.ec2.TerminateInstances(ctx, &ec2.TerminateInstancesInput{InstanceIds: []string{r.id}})
			if err != nil {
				return err
			}
			// Terminated servers stay listed for about an hour, and terminating
			// one again is no error.
			for _, i := range out.TerminatingInstances {
				if i.PreviousState == nil {
					continue
				}
				switch i.PreviousState.Name {
				case ec2types.InstanceStateNameTerminated:
					return errGone
				case ec2types.InstanceStateNameShuttingDown:
					// An error, so that a server that hangs like this is
					// noticed once it's overdue.
					return errors.New("still shutting down")
				}
			}
			return nil
		}},
		// Rules go before their groups, because a group that another group's
		// rule names can't be deleted.
		"ec2:security-group-rule": {orderRules, deleteRule},
		"ec2:vpc-endpoint": {orderInterfaces, func(c *clients, ctx context.Context, r resource) error {
			out, err := c.ec2.DeleteVpcEndpoints(ctx, &ec2.DeleteVpcEndpointsInput{VpcEndpointIds: []string{r.id}})
			if err != nil {
				return err
			}
			// This call reports failures in its answer.
			for _, u := range out.Unsuccessful {
				if u.Error != nil {
					return &awsError{aws.ToString(u.Error.Code), aws.ToString(u.Error.Message)}
				}
			}
			return nil
		}},
		"ec2:network-interface": {orderInterfaces, func(c *clients, ctx context.Context, r resource) error {
			_, err := c.ec2.DeleteNetworkInterface(ctx, &ec2.DeleteNetworkInterfaceInput{NetworkInterfaceId: aws.String(r.id)})
			return err
		}},
		"ec2:volume": {orderInterfaces, func(c *clients, ctx context.Context, r resource) error {
			_, err := c.ec2.DeleteVolume(ctx, &ec2.DeleteVolumeInput{VolumeId: aws.String(r.id)})
			return err
		}},
		"ec2:security-group": {orderSecurityGroups, func(c *clients, ctx context.Context, r resource) error {
			_, err := c.ec2.DeleteSecurityGroup(ctx, &ec2.DeleteSecurityGroupInput{GroupId: aws.String(r.id)})
			return err
		}},
		"ec2:internet-gateway": {orderGateways, deleteGateway},
		"ec2:subnet": {orderSubnets, func(c *clients, ctx context.Context, r resource) error {
			_, err := c.ec2.DeleteSubnet(ctx, &ec2.DeleteSubnetInput{SubnetId: aws.String(r.id)})
			return err
		}},
		"ec2:route-table": {orderRouteTables, func(c *clients, ctx context.Context, r resource) error {
			_, err := c.ec2.DeleteRouteTable(ctx, &ec2.DeleteRouteTableInput{RouteTableId: aws.String(r.id)})
			return err
		}},
		"ec2:vpc": {orderNetworks, func(c *clients, ctx context.Context, r resource) error {
			_, err := c.ec2.DeleteVpc(ctx, &ec2.DeleteVpcInput{VpcId: aws.String(r.id)})
			return err
		}},
	} {
		kinds[name] = k
	}
}

// A rule can only be removed from the side it's on, so look that up first.
func deleteRule(c *clients, ctx context.Context, r resource) error {
	out, err := c.ec2.DescribeSecurityGroupRules(ctx, &ec2.DescribeSecurityGroupRulesInput{SecurityGroupRuleIds: []string{r.id}})
	if err != nil {
		return err
	}
	if len(out.SecurityGroupRules) == 0 {
		return errGone
	}
	rule := out.SecurityGroupRules[0]
	if aws.ToBool(rule.IsEgress) {
		_, err = c.ec2.RevokeSecurityGroupEgress(ctx, &ec2.RevokeSecurityGroupEgressInput{GroupId: rule.GroupId, SecurityGroupRuleIds: []string{r.id}})
	} else {
		_, err = c.ec2.RevokeSecurityGroupIngress(ctx, &ec2.RevokeSecurityGroupIngressInput{GroupId: rule.GroupId, SecurityGroupRuleIds: []string{r.id}})
	}
	return err
}

// An internet gateway has to be taken off its network before it can go.
func deleteGateway(c *clients, ctx context.Context, r resource) error {
	out, err := c.ec2.DescribeInternetGateways(ctx, &ec2.DescribeInternetGatewaysInput{InternetGatewayIds: []string{r.id}})
	if err != nil {
		return err
	}
	var errs []error
	for _, g := range out.InternetGateways {
		for _, a := range g.Attachments {
			_, err := c.ec2.DetachInternetGateway(ctx, &ec2.DetachInternetGatewayInput{InternetGatewayId: aws.String(r.id), VpcId: a.VpcId})
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	_, err = c.ec2.DeleteInternetGateway(ctx, &ec2.DeleteInternetGatewayInput{InternetGatewayId: aws.String(r.id)})
	return err
}

// awsError is an error that AWS put inside an answer, made to look like the others.
type awsError struct{ code, message string }

func (e *awsError) Error() string     { return e.code + ": " + e.message }
func (e *awsError) ErrorCode() string { return e.code }
