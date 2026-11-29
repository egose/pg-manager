package kube

import (
	"context"
	"fmt"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Leave room for form/body reads and the response within the main server's write timeout.
const preflightTimeout = 25 * time.Second

// ClusterRef identifies one PostgresCluster within a configured Kubernetes context.
type ClusterRef struct {
	Context   string `json:"context"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// FailoverPreflightRequest identifies an active source and standby target.
type FailoverPreflightRequest struct {
	Source ClusterRef `json:"source"`
	Target ClusterRef `json:"target"`
}

// PreflightCheck is one Kubernetes-visible validation result.
type PreflightCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Message string `json:"message"`
}

// FailoverPlan separates Kubernetes readiness from mandatory external safety gates.
type FailoverPlan struct {
	Source           ClusterRef       `json:"source"`
	Target           ClusterRef       `json:"target"`
	SourcePrimaryPod string           `json:"sourcePrimaryPod,omitempty"`
	KubernetesReady  bool             `json:"kubernetesReady"`
	Checks           []PreflightCheck `json:"checks"`
	ExternalGates    []string         `json:"externalGates"`
	Steps            []string         `json:"steps"`
}

// PreflightFailover performs read-only validation for a planned transition and returns an ordered plan.
// A true KubernetesReady result is not authorization to promote or switch traffic.
func (s *Service) PreflightFailover(ctx context.Context, request FailoverPreflightRequest) (*FailoverPlan, error) {
	if err := validateNames(request.Source.Namespace, request.Source.Name); err != nil {
		return nil, fmt.Errorf("source: %w", err)
	}
	if err := validateNames(request.Target.Namespace, request.Target.Name); err != nil {
		return nil, fmt.Errorf("target: %w", err)
	}
	sourceService, err := s.ForContext(request.Source.Context)
	if err != nil {
		return nil, fmt.Errorf("source: %w", err)
	}
	targetService, err := s.ForContext(request.Target.Context)
	if err != nil {
		return nil, fmt.Errorf("target: %w", err)
	}
	request.Source.Context = sourceService.Context()
	request.Target.Context = targetService.Context()
	if request.Source.Context == request.Target.Context {
		return nil, badRequest("source and target must use different Kubernetes contexts")
	}

	plan := &FailoverPlan{
		Source: request.Source, Target: request.Target, KubernetesReady: true,
		Checks: []PreflightCheck{},
		ExternalGates: []string{
			"verify-target-replication-lineage",
			"quiesce-writes-and-record-source-lsn",
			"verify-source-fencing",
			"verify-target-replay-freshness",
			"verify-post-promotion-sql-writability",
			"switch-gtm-dns-only-after-writability",
		},
		Steps: []string{
			"Verify externally that the target follows this source: check the database system identifier, expected WAL timeline, and streaming or archive source.",
			"Quiesce application writes and record the source primary's final WAL/LSN position using an external database procedure.",
			"Fence the source using the shutdown action (spec.shutdown=true) and independently verify that all source PGO data pods are gone.",
			"Verify that target replay has reached the recorded source position and that required WAL/archive input is current.",
			"Promote the target using the promote-standby action (spec.standby.enabled=false) after verifying that the old primary is fenced.",
			"Wait for target observed generation, ready instances, and exactly one ready primary pod.",
			"Verify pg_is_in_recovery()=false and complete a transactional write probe on the target.",
			"Only after writability is proven, allow GTM/DNS or application traffic to use the target.",
			"Keep the source fenced, monitor archiving/replication, and follow the approved failback/data-preservation policy.",
		},
	}

	ctx, cancel := context.WithTimeout(ctx, preflightTimeout)
	defer cancel()
	var sourceSite, targetSite preflightSite
	var checks sync.WaitGroup
	checks.Go(func() {
		sourceSite.detail, sourceSite.readError = sourceService.Get(ctx, request.Source.Namespace, request.Source.Name)
	})
	checks.Go(func() {
		targetSite.detail, targetSite.readError = targetService.Get(ctx, request.Target.Namespace, request.Target.Name)
	})
	checks.Go(func() {
		sourceSite.patchError = sourceService.authorize(ctx, "patch", request.Source.Namespace, request.Source.Name)
	})
	checks.Go(func() {
		targetSite.patchError = targetService.authorize(ctx, "patch", request.Target.Namespace, request.Target.Name)
	})
	checks.Wait()
	plan.addSiteChecks("source", sourceSite)
	plan.addSiteChecks("target", targetSite)

	source, target := sourceSite.detail, targetSite.detail
	if source != nil {
		primary, readyPrimaries := readyPrimary(source)
		if readyPrimaries == 1 {
			plan.SourcePrimaryPod = primary.Name
			plan.pass("source.singlePrimary", "exactly one ready primary pod: "+primary.Name)
		} else {
			plan.fail("source.singlePrimary", fmt.Sprintf("found %d ready primary pods; fencing and split-brain review are required", readyPrimaries))
		}
		plan.check("source.active", !source.Summary.Standby, "source is not configured as a standby", "source spec.standby.enabled must be false")
		plan.check("source.notShutdown", !source.Summary.Shutdown, "source is running", "source is already shut down; verify its fencing and final write position externally")
		plan.check("source.observedGeneration", generationObserved(source.Summary), "operator observed the current generation", "operator has not observed the current generation")
	}
	if target != nil {
		plan.check("target.standby", target.Summary.Standby, "target spec.standby.enabled=true", "target is not a standby; refusing to treat it as a promotion candidate")
		plan.check("target.notShutdown", !target.Summary.Shutdown, "target is running", "target is shut down and cannot be assessed as ready")
		plan.check("target.observedGeneration", generationObserved(target.Summary), "operator observed the current generation", "operator has not observed the current generation")
		plan.check("target.instancesReady", instancesReady(target.Resource), "operator reports all configured target instances ready", "operator does not report all configured target instances ready")
		if target.Warning == "" {
			leader, leaders := readyPrimary(target)
			plan.check("target.singleStandbyLeader", leaders == 1, "exactly one ready standby leader pod: "+leader.Name,
				fmt.Sprintf("found %d ready standby leader pods; expected exactly one", leaders))
			ready := 0
			for _, pod := range target.Pods {
				if pod.Ready {
					ready++
				}
			}
			plan.check("target.liveReadyInstances", ready > 0 && ready == target.Summary.Instances, "ready data pod count matches the operator's instance count",
				fmt.Sprintf("found %d ready data pods for %d reported instances", ready, target.Summary.Instances))
		}
		repoName, _, _ := unstructured.NestedString(target.Resource.Object, "spec", "standby", "repoName")
		host, _, _ := unstructured.NestedString(target.Resource.Object, "spec", "standby", "host")
		plan.check("target.standbySource", repoName != "" || host != "", "standby repoName or streaming host is configured", "standby has neither repoName nor streaming host")
	}
	if source != nil && target != nil {
		plan.check("clusters.postgresVersion", source.Summary.PostgresVersion != "" && source.Summary.PostgresVersion == target.Summary.PostgresVersion,
			"source and target PostgreSQL major versions match", "source and target PostgreSQL major versions are missing or differ")
	}
	return plan, nil
}

type preflightSite struct {
	detail     *Detail
	readError  error
	patchError error
}

func (p *FailoverPlan) addSiteChecks(name string, site preflightSite) {
	if site.readError != nil {
		p.fail(name+".access", site.readError.Error())
	} else {
		p.pass(name+".access", "PostgresCluster read completed")
		p.check(name+".podAccess", site.detail.Warning == "", name+" pods are readable", site.detail.Warning)
	}
	if site.patchError != nil {
		p.fail(name+".patchAuthorization", site.patchError.Error())
	} else {
		p.pass(name+".patchAuthorization", "SelfSubjectAccessReview allowed patch")
	}
}

func (p *FailoverPlan) pass(name, message string) {
	p.Checks = append(p.Checks, PreflightCheck{Name: name, Status: "passed", Message: message})
}

func (p *FailoverPlan) fail(name, message string) {
	p.KubernetesReady = false
	p.Checks = append(p.Checks, PreflightCheck{Name: name, Status: "failed", Message: message})
}

func (p *FailoverPlan) check(name string, passed bool, success, failure string) {
	if passed {
		p.pass(name, success)
		return
	}
	p.fail(name, failure)
}
