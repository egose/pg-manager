package metrics

import (
	"fmt"
	"strconv"
	"strings"
)

// ClusterQuery is an operator-configured PromQL expression with cluster selectors.
type ClusterQuery struct {
	expression string
}

func ParseClusterQuery(expression string) (*ClusterQuery, error) {
	if expression == "" {
		return nil, nil
	}
	for _, placeholder := range []string{"{{context}}", "{{namespace}}", "{{name}}"} {
		if !strings.Contains(expression, placeholder) {
			return nil, fmt.Errorf("cluster metrics query must include %s", placeholder)
		}
	}
	return &ClusterQuery{expression: expression}, nil
}

func (q *ClusterQuery) ForCluster(contextName, namespace, name string) string {
	return strings.NewReplacer(
		"{{context}}", strconv.Quote(contextName),
		"{{namespace}}", strconv.Quote(namespace),
		"{{name}}", strconv.Quote(name),
	).Replace(q.expression)
}
