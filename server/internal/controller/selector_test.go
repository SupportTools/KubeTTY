package controller

import (
	"testing"

	"k8s.io/apimachinery/pkg/labels"
)

func TestProjectPodSelectorMatchesOnlyThatProjectsPods(t *testing.T) {
	selector, err := labels.Parse(ProjectPodSelector("alpha"))
	if err != nil {
		t.Fatalf("parse selector: %v", err)
	}

	alpha := BuildDeployment(testProject("alpha"), testConfig(), "")
	if !selector.Matches(labels.Set(alpha.Spec.Template.Labels)) {
		t.Errorf("selector %q does not match alpha pod labels %v", selector, alpha.Spec.Template.Labels)
	}
	other := BuildDeployment(testProject("alphabet"), testConfig(), "")
	if selector.Matches(labels.Set(other.Spec.Template.Labels)) {
		t.Errorf("selector %q matches another project's pod labels %v", selector, other.Spec.Template.Labels)
	}

	if _, ok := findContainer(alpha, ProjectContainerName); !ok {
		t.Errorf("project pod has no %q container", ProjectContainerName)
	}
}
