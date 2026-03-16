apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: platform-root
  namespace: argocd
  finalizers:
    - resources-finalizer.argocd.argoproj.io
spec:
  destination:
    namespace: argocd
    server: https://kubernetes.default.svc
  project: default
  source:
    repoURL: ${GITOPS_REPO_URL}
    targetRevision: ${GITOPS_TARGET_REVISION}
    path: platform/root-chart
    helm:
      releaseName: platform-root
      valueFiles:
        - values-k3d.yaml
      values: |
        cluster:
          name: ${CLUSTER_NAME}
          apiVIP: ${API_VIP}
          domain: ${CLUSTER_DOMAIN}
        gitops:
          repoURL: ${GITOPS_REPO_URL}
          targetRevision: ${GITOPS_TARGET_REVISION}
        versions:
          metallbChart: ${METALLB_CHART_VERSION}
          certManagerChart: ${CERT_MANAGER_CHART_VERSION}
          istioChart: ${ISTIO_CHART_VERSION}
          vaultChart: ${VAULT_CHART_VERSION}
          kubePrometheusStackChart: ${KUBE_PROMETHEUS_STACK_CHART_VERSION}
        vault:
          replicas: ${VAULT_REPLICAS}
          storageSize: ${VAULT_STORAGE_SIZE}
  syncPolicy:
    automated:
      prune: true
      selfHeal: true
    syncOptions:
      - CreateNamespace=true
      - ServerSideApply=true

