package mojaloop

import "context"

func dfspMetricsResources(namespace string) []map[string]any {
	pods := map[string]string{"app": "scheme-adapter"}
	return []map[string]any{
		{
			"apiVersion": "v1", "kind": "Service",
			"metadata": map[string]any{
				"name": "scheme-adapter-metrics", "namespace": dfspOperatorNamespace,
				"labels": map[string]string{"rasul.mojaloop.io/monitoring": "dfsp-adapter"},
			},
			"spec": map[string]any{
				"type": "ClusterIP", "selector": pods,
				"ports": []map[string]any{{"name": "metrics", "port": 4004, "targetPort": 4004}},
			},
		},
		{
			"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy",
			"metadata": map[string]string{"name": "scheme-adapter-metrics", "namespace": dfspOperatorNamespace},
			"spec": map[string]any{
				"podSelector": map[string]any{"matchLabels": pods},
				"policyTypes": []string{"Ingress"},
				"ingress": []map[string]any{{
					"from": []map[string]any{{
						"namespaceSelector": map[string]any{"matchLabels": map[string]string{"kubernetes.io/metadata.name": namespace}},
						"podSelector":       map[string]any{"matchLabels": map[string]string{"app.kubernetes.io/name": "prometheus"}},
					}},
					"ports": []map[string]any{{"port": 4004, "protocol": "TCP"}},
				}},
			},
		},
	}
}

func (d *dashboard) monitoringCluster() (cluster, monitoringProfile) {
	if d.currentRole() == roleDFSP {
		return d.dfsp, dfspMonitoring
	}
	return d.cluster, hubMonitoring
}

func (d *dashboard) dfspReadyForMonitoring(ctx context.Context) bool {
	settings, err := d.dfspSettings()
	if d.dfspBootstrap == nil || err != nil || settings.DFSP == "" {
		return false
	}
	deployment, err := d.dfsp.dfspDeployment(ctx, settings.DFSP)
	return err == nil && deployment.Spec.Replicas > 0 && deployment.Status.ReadyReplicas > 0
}
