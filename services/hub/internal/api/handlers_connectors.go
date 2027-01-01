package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"
	"strings"

	"github.com/ainsel-project/ainsel/services/hub/internal/authz"
	"github.com/ainsel-project/ainsel/services/hub/internal/httpx"
	connectorv1alpha1 "github.com/ainsel-project/ainsel/shared/api/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// WebhookConnectorCreateRequest is the POST body for creating a
// WebhookConnector.
type WebhookConnectorCreateRequest struct {
	Name            string `json:"name"`
	GroupID         string `json:"groupId"`
	SignatureHeader string `json:"signatureHeader"`
	// DeliveryHeader names the header a generic sender puts its per-delivery
	// id in (spec.deliveryHeader); optional — the well-known ones are always read.
	DeliveryHeader string `json:"deliveryHeader,omitempty"`
	// ManagedBy stamps this connector's author at create. A plugin-authenticated
	// caller may name itself ("plugin-<its id>"); any other value is a 400 and
	// every other caller's value is ignored (the connector stays console-owned).
	ManagedBy string `json:"managedBy,omitempty"`
}

// WebhookConnectorUpdateRequest is the PUT body for updating a
// WebhookConnector; a field that is absent keeps its current value.
type WebhookConnectorUpdateRequest struct {
	Name     string `json:"name,omitempty"`
	Disabled *bool  `json:"disabled,omitempty"`
}

// WebhookConnectorResponse is the REST representation of a
// WebhookConnector.
type WebhookConnectorResponse struct {
	ID                 string                  `json:"id"`
	Name               string                  `json:"name"`
	SignatureHeader    string                  `json:"signatureHeader"`
	DeliveryHeader     string                  `json:"deliveryHeader,omitempty"`
	WebhookEndpoint    string                  `json:"webhookEndpoint,omitempty"`
	WebhookSecretValue string                  `json:"webhookSecretValue,omitempty"`
	Status             *WebhookConnectorStatus `json:"status,omitempty"`
	Disabled           bool                    `json:"disabled"`
	// ManagedBy names the external system that authors this connector
	// (spec.managedBy). Any non-empty value other than "user" means the
	// console renders it read-only and the hub refuses every mutation
	// (update, delete, rotate-secret) with 409 — except to the plugin the value
	// names. Read-only on update; a plugin caller may stamp its own value at
	// create (see WebhookConnectorCreateRequest).
	ManagedBy string `json:"managedBy,omitempty"`
	// GroupID is the authz group the connector belongs to, as recorded at
	// create time. Reported on the single-connector GET only (the list stays
	// free of per-row ownership lookups); empty when access control is off or
	// no group was recorded, which leaves the console rendering no group row.
	GroupID string `json:"groupId,omitempty"`
}

// WebhookConnectorStatus mirrors the CRD status: overall readiness plus the
// conditions as the operator wrote them.
type WebhookConnectorStatus struct {
	Ready      bool        `json:"ready"`
	Conditions interface{} `json:"conditions,omitempty"`
}

func (s *Server) handleConnectors(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet:
		s.listConnectors(ctx, w, r)
	case http.MethodPost:
		s.createConnector(ctx, w, r)
	default:
		httpx.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleConnector(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/connectors/")
	if path == "" {
		httpx.WriteError(w, http.StatusBadRequest, "missing connector name")
		return
	}

	if parts := strings.SplitN(path, "/", 2); len(parts) == 2 {
		name, action := parts[0], parts[1]
		if action == "rotate-secret" && r.Method == http.MethodPost {
			if !s.requireWrite(w, r, "connector", name) {
				return
			}
			s.rotateConnectorSecret(r, w, name)
			return
		}
		httpx.WriteError(w, http.StatusNotFound, "not found")
		return
	}

	name := path
	switch r.Method {
	case http.MethodGet:
		if !s.requireRead(w, r, "connector", name) {
			return
		}
		s.getConnector(ctx, w, name)
	case http.MethodPut:
		if !s.requireWrite(w, r, "connector", name) {
			return
		}
		s.updateConnector(ctx, w, r, name)
	case http.MethodDelete:
		if !s.requireWrite(w, r, "connector", name) {
			return
		}
		s.deleteConnector(r, w, name)
	default:
		httpx.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) listConnectors(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	page, err := ParsePageParams(r.URL.Query())
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}

	var list connectorv1alpha1.WebhookConnectorList
	if err := s.client.List(ctx, &list, client.InNamespace(s.ns)); err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Filter to resources the caller can access.
	if !s.callerIsAdmin(r) {
		names := make([]string, len(list.Items))
		for i, c := range list.Items {
			names[i] = c.Name
		}
		set := toAccessSet(s.filterByAccess(r, "connector", names))
		filtered := list.Items[:0]
		for _, c := range list.Items {
			if set[c.Name] {
				filtered = append(filtered, c)
			}
		}
		list.Items = filtered
	}

	results := make([]WebhookConnectorResponse, 0, len(list.Items))
	for _, c := range list.Items {
		results = append(results, toWebhookConnectorResponse(c))
	}
	sort.Slice(results, func(i, j int) bool { return results[i].ID < results[j].ID })

	total := len(results)
	lo, hi := page.Slice(total)
	items := results[lo:hi]
	if items == nil {
		items = []WebhookConnectorResponse{}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"items":      items,
		"total":      total,
		"page":       page.Page,
		"pageSize":   page.PageSize,
		"totalPages": page.TotalPages(total),
	})
}

func (s *Server) getConnector(ctx context.Context, w http.ResponseWriter, name string) {
	nn := types.NamespacedName{Name: name, Namespace: s.ns}
	var c connectorv1alpha1.WebhookConnector
	if err := s.client.Get(ctx, nn, &c); err != nil {
		httpx.WriteError(w, http.StatusNotFound, "connector not found")
		return
	}
	resp := toWebhookConnectorResponse(c)
	rg, err := s.authzStore.GetResourceGroup(ctx, "connector", name)
	if err != nil {
		// Group row is best-effort enrichment; degrade to no group but keep it diagnosable.
		slog.Warn("get connector resource group", "error", err, "connector", name)
	} else if rg != nil {
		resp.GroupID = rg.GroupID
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

func (s *Server) createConnector(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	var req WebhookConnectorCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if req.Name == "" {
		httpx.WriteError(w, http.StatusBadRequest, "name is required")
		return
	}

	// Author stamping (issue #190): only a plugin caller naming itself gets a
	// managed connector; every other caller stays "user" as before.
	managedBy, mbErr := resolveCreateManagedBy(requestCaller(r), req.ManagedBy)
	if writeCreateManagedBy(w, mbErr) {
		return
	}

	// Validate group membership for resource creation.
	req.GroupID = s.resolveGroupID(req.GroupID)
	if req.GroupID == "" {
		httpx.WriteError(w, http.StatusBadRequest, "groupId is required")
		return
	}
	if !s.requireGroupWrite(w, r, req.GroupID) {
		return
	}

	webhookHMAC, err := generateWebhookSecret()
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "failed to generate webhook secret: "+err.Error())
		return
	}

	id := generateID("c")
	secretName := webhookSecretName(id)
	if err := s.createSecret(ctx, secretName,
		map[string][]byte{"secret": []byte(webhookHMAC)},
		map[string]string{webhookConnectorLabel: id},
	); err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "failed to create webhook secret: "+err.Error())
		return
	}

	imageRef, err := s.connectorCfg.WebhookImage()
	if err != nil {
		_ = s.deleteSecret(ctx, secretName)
		httpx.WriteError(w, http.StatusInternalServerError, "failed to resolve image: "+err.Error())
		return
	}

	webhookEndpoint := s.connectorCfg.WebhookEndpoint(id)
	signatureHeader := req.SignatureHeader
	if signatureHeader == "" {
		signatureHeader = "X-Hub-Signature-256"
	}

	connector := &connectorv1alpha1.WebhookConnector{
		ObjectMeta: metav1.ObjectMeta{
			Name:      id,
			Namespace: s.ns,
		},
		Spec: connectorv1alpha1.WebhookConnectorSpec{
			DisplayName:     req.Name,
			WebhookEndpoint: webhookEndpoint,
			SignatureHeader: signatureHeader,
			DeliveryHeader:  strings.TrimSpace(req.DeliveryHeader),
			WebhookSecret: connectorv1alpha1.SecretKeyRef{
				SecretRef: connectorv1alpha1.SecretRef{
					Name: secretName,
					Key:  "secret",
				},
			},
			Image: connectorv1alpha1.ConnectorImage{
				Repository: imageRef.Repository,
				Tag:        imageRef.Tag,
				Digest:     imageRef.Digest,
			},
			ManagedBy: crManagedBy(managedBy),
		},
	}
	connector.APIVersion = "ainsel.dev/v1alpha1"
	connector.Kind = "WebhookConnector"

	if err := s.client.Create(ctx, connector); err != nil {
		_ = s.deleteSecret(ctx, secretName)
		httpx.WriteError(w, http.StatusInternalServerError, "failed to create connector: "+err.Error())
		return
	}

	s.assignGroup(ctx, authz.ResourceConnector, id, req.GroupID)

	resp := toWebhookConnectorResponse(*connector)
	resp.WebhookSecretValue = webhookHMAC
	httpx.WriteJSON(w, http.StatusCreated, resp)
}

func (s *Server) updateConnector(ctx context.Context, w http.ResponseWriter, r *http.Request, name string) {
	var req WebhookConnectorUpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}

	nn := types.NamespacedName{Name: name, Namespace: s.ns}
	var c connectorv1alpha1.WebhookConnector
	if err := s.client.Get(ctx, nn, &c); err != nil {
		httpx.WriteError(w, http.StatusNotFound, "connector not found")
		return
	}
	if isManagedCRForRequest(r, c.Spec.ManagedBy) {
		writeManagedConflict(w, "connector", c.Spec.ManagedBy)
		return
	}

	if req.Name != "" {
		c.Spec.DisplayName = req.Name
	}
	if req.Disabled != nil {
		c.Spec.Disabled = *req.Disabled
	}

	if err := s.client.Update(ctx, &c); err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, toWebhookConnectorResponse(c))
}

func (s *Server) deleteConnector(r *http.Request, w http.ResponseWriter, name string) {
	ctx := r.Context()
	nn := types.NamespacedName{Name: name, Namespace: s.ns}
	var c connectorv1alpha1.WebhookConnector
	if err := s.client.Get(ctx, nn, &c); err != nil {
		httpx.WriteError(w, http.StatusNotFound, "connector not found")
		return
	}
	if isManagedCRForRequest(r, c.Spec.ManagedBy) {
		writeManagedConflict(w, "connector", c.Spec.ManagedBy)
		return
	}

	if err := s.client.Delete(ctx, &c); err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = s.deleteSecret(ctx, webhookSecretName(name))

	if err := s.authzStore.DeleteResourceGroup(ctx, "connector", name); err != nil {
		slog.Error("delete ownership", "error", err, "resource", name)
	}
	w.WriteHeader(http.StatusNoContent)
}

func toWebhookConnectorResponse(c connectorv1alpha1.WebhookConnector) WebhookConnectorResponse {
	resp := WebhookConnectorResponse{
		ID:              c.Name,
		Name:            c.Spec.DisplayName,
		SignatureHeader: c.Spec.SignatureHeader,
		DeliveryHeader:  c.Spec.DeliveryHeader,
		WebhookEndpoint: c.Spec.WebhookEndpoint,
		Disabled:        c.Spec.Disabled,
		ManagedBy:       c.Spec.ManagedBy,
	}
	if len(c.Status.Conditions) > 0 {
		s := &WebhookConnectorStatus{Conditions: c.Status.Conditions}
		for _, cond := range c.Status.Conditions {
			if cond.Type == "Ready" && cond.Status == metav1.ConditionTrue {
				s.Ready = true
			}
		}
		resp.Status = s
	}
	return resp
}

func (s *Server) rotateConnectorSecret(r *http.Request, w http.ResponseWriter, name string) {
	ctx := r.Context()
	nn := types.NamespacedName{Name: name, Namespace: s.ns}
	var c connectorv1alpha1.WebhookConnector
	if err := s.client.Get(ctx, nn, &c); err != nil {
		httpx.WriteError(w, http.StatusNotFound, "connector not found")
		return
	}
	// Rotating the HMAC key rewrites the Secret an external author wired into
	// its sender — a mutation of the managed connector's contract, unless the
	// caller is the plugin named in the value.
	if isManagedCRForRequest(r, c.Spec.ManagedBy) {
		writeManagedConflict(w, "connector", c.Spec.ManagedBy)
		return
	}

	newHMAC, err := generateWebhookSecret()
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "failed to generate webhook secret: "+err.Error())
		return
	}

	var sec corev1.Secret
	snn := types.NamespacedName{Name: webhookSecretName(name), Namespace: s.ns}
	if err := s.client.Get(ctx, snn, &sec); err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "failed to fetch webhook secret: "+err.Error())
		return
	}
	sec.Data = map[string][]byte{"secret": []byte(newHMAC)}
	if err := s.client.Update(ctx, &sec); err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "failed to update webhook secret: "+err.Error())
		return
	}

	resp := toWebhookConnectorResponse(c)
	resp.WebhookSecretValue = newHMAC
	httpx.WriteJSON(w, http.StatusOK, resp)
}
