apiVersion: k3d.io/v1alpha5
kind: Simple
metadata:
  name: ${CLUSTER_NAME}
servers: 1
agents: ${K3D_AGENTS}
image: ${K3D_K3S_IMAGE}
subnet: ${K3D_SUBNET}
token: ${K3S_TOKEN}
kubeAPI:
  host: ${K3D_API_HOST}
  hostIP: ${K3D_API_HOST}
  hostPort: "${K3D_API_PORT}"
ports:
  - port: ${K3D_HTTP_PORT}:80
    nodeFilters:
      - loadbalancer
  - port: ${K3D_HTTPS_PORT}:443
    nodeFilters:
      - loadbalancer
volumes:
  - volume: ${K3D_VAULT_SOFTHSM_DIR}:/var/lib/k3d-vault-softhsm
    nodeFilters:
      - server:*
      - agent:*
options:
  k3d:
    wait: true
    timeout: 300s
  k3s:
    extraArgs:
      - arg: --disable=traefik
        nodeFilters:
          - server:*
      - arg: --flannel-backend=none
        nodeFilters:
          - server:*
      - arg: --disable-network-policy
        nodeFilters:
          - server:*
    nodeLabels:
      - label: platform.codex.io/ingress-node=true
        nodeFilters:
          - agent:*
      - label: platform.codex.io/vault-node=true
        nodeFilters:
          - agent:*
