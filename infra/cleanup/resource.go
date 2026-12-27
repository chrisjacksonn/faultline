package cleanup

import "strings"

// resource is one tagged thing on AWS.
type resource struct {
	kind string // what it is, such as "rds:db"
	id   string // what the calls that delete it need
	arn  string
	tags map[string]string
}

func (r resource) String() string { return r.kind + " " + r.id }

// parseARN works out what a thing is from its ARN, which looks like
// arn:aws:service:region:account:type:name or ...:type/name.
func parseARN(arn string) resource {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) < 6 {
		return resource{kind: "unknown", id: arn, arn: arn}
	}
	service, rest := parts[2], parts[5]
	if service == "s3" { // a bucket's ARN is just its name
		return resource{kind: "s3:bucket", id: rest, arn: arn}
	}
	kind, id := rest, ""
	if i := strings.IndexAny(rest, ":/"); i >= 0 {
		kind, id = rest[:i], rest[i+1:]
	}
	switch {
	case service == "logs":
		id = strings.TrimSuffix(id, ":*")
	// The ARN of /a/b is parameter/a/b, so the first slash is part of the name.
	case service == "ssm" && strings.Contains(id, "/"):
		id = "/" + id
	}
	return resource{kind: service + ":" + kind, id: id, arn: arn}
}
