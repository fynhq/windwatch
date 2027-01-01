package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fynhq/windwatch/internal/model"
	outboundproxy "github.com/fynhq/windwatch/internal/proxy"
	"github.com/fynhq/windwatch/internal/store"
)

const proxyTestTarget = "example.com:443"

type proxyFormValues struct {
	Name               string
	Type               model.ProxyType
	Address            string
	Username           string
	Password           string
	PasswordCiphertext string
}

type proxyOption struct {
	ID      int64
	Name    string
	Type    model.ProxyType
	Address string
}

func proxyOptions(proxies []model.Proxy) []proxyOption {
	options := make([]proxyOption, 0, len(proxies))
	for _, proxy := range proxies {
		options = append(options, proxyOption{
			ID:      proxy.ID,
			Name:    proxy.Name,
			Type:    proxy.Type,
			Address: proxy.Address,
		})
	}
	return options
}

type proxySettingsPage struct {
	pageData
	Proxies          []proxyOption
	ProxyForm        proxyFormValues
	ProxyFormOpen    bool
	ProxyFormEdit    bool
	ProxyFormAction  string
	ProxyTestAction  string
	ProxyTestDetail  string
	ProxyTypeOptions []model.ProxyType
}

func (s *Server) loadProxySettingsPage(r *http.Request, auth model.AuthInfo) (proxySettingsPage, error) {
	base := s.newSettingsSectionPage(r, auth, "proxies")
	proxies, err := s.store.ListProxies(r.Context())
	if err != nil {
		return proxySettingsPage{}, err
	}
	return proxySettingsPage{
		pageData:         base,
		Proxies:          proxyOptions(proxies),
		ProxyFormAction:  "/settings/proxies",
		ProxyTestAction:  "/settings/proxies/test",
		ProxyTypeOptions: []model.ProxyType{model.ProxyHTTP, model.ProxySOCKS5},
	}, nil
}

func (s *Server) handleProxyTest(w http.ResponseWriter, r *http.Request, auth model.AuthInfo) {
	if !s.authorizedPost(w, r, auth) {
		return
	}
	var existing *model.Proxy
	if idValue := r.PathValue("id"); idValue != "" {
		id, err := strconv.ParseInt(idValue, 10, 64)
		if err != nil || id <= 0 {
			s.renderError(w, r, http.StatusNotFound, "error.proxyNotFound")
			return
		}
		proxy, err := s.store.ProxyByID(r.Context(), id)
		if errors.Is(err, store.ErrNotFound) {
			s.renderError(w, r, http.StatusNotFound, "error.proxyNotFound")
			return
		}
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, "error.internal")
			return
		}
		existing = &proxy
	}

	values := parseProxyForm(r)
	endpointUnchanged := existing != nil &&
		proxyEndpointUnchanged(*existing, values.Type, strings.TrimSpace(values.Address), values.Username)
	password := values.Password
	if password == "" && values.PasswordCiphertext != "" {
		if existing != nil && !endpointUnchanged && values.PasswordCiphertext == existing.PasswordEnc {
			s.renderProxyTestError(w, r, auth, values, existing, "error.proxyPasswordRequired", "")
			return
		}
		decrypted, err := s.proxyFormPassword(values.PasswordCiphertext)
		if err != nil {
			s.renderProxyTestError(w, r, auth, values, existing, "error.invalidRequest", "")
			return
		}
		password = decrypted
	}
	if password == "" && existing != nil && existing.PasswordEnc != "" {
		if !endpointUnchanged {
			s.renderProxyTestError(w, r, auth, values, existing, "error.proxyPasswordRequired", "")
			return
		}
		decrypted, err := s.store.ProxyPassword(r.Context(), *existing)
		if err != nil {
			s.log.Error("decrypt proxy password for test", "proxy_id", existing.ID, "error", err)
			s.renderError(w, r, http.StatusInternalServerError, "error.internal")
			return
		}
		password = decrypted
	}
	config, err := outboundproxy.NewConfig(values.Type, strings.TrimSpace(values.Address), values.Username, password)
	if err != nil {
		key := "error.proxyAddress"
		if values.Type != model.ProxyHTTP && values.Type != model.ProxySOCKS5 {
			key = "error.proxyType"
		}
		s.renderProxyTestError(w, r, auth, values, existing, key, "")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := outboundproxy.CheckConnectivity(ctx, config, proxyTestTarget, 8*time.Second); err != nil {
		s.log.Warn("proxy connectivity test failed", "address", config.Address, "error", err)
		s.renderProxyTestError(w, r, auth, values, existing, "error.proxyTestFailed", truncateDetail(err.Error()))
		return
	}

	s.renderProxyTestSuccess(w, r, auth, values, existing)
}

func (s *Server) renderProxyTestSuccess(w http.ResponseWriter, r *http.Request, auth model.AuthInfo, values proxyFormValues, existing *model.Proxy) {
	s.renderProxyTestResult(w, r, auth, values, existing, "notice.proxyTestOK", "", "", http.StatusOK)
}

func (s *Server) renderProxyTestError(w http.ResponseWriter, r *http.Request, auth model.AuthInfo, values proxyFormValues, existing *model.Proxy, errorKey, detail string) {
	s.renderProxyTestResult(w, r, auth, values, existing, "", errorKey, detail, http.StatusBadRequest)
}

func (s *Server) renderProxyTestResult(w http.ResponseWriter, r *http.Request, auth model.AuthInfo, values proxyFormValues, existing *model.Proxy, noticeKey, errorKey, detail string, status int) {
	page, err := s.loadProxySettingsPage(r, auth)
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	if err := s.prepareProxyPassword(&values); err != nil {
		s.log.Error("prepare proxy password for render", "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	page.ProxyFormOpen = true
	page.ProxyForm = values
	if noticeKey != "" {
		page.Notice = page.I18n.T(noticeKey)
	}
	if errorKey != "" {
		page.Error = page.I18n.T(errorKey)
	}
	page.ProxyTestDetail = detail
	if existing != nil {
		page.ProxyFormEdit = true
		page.ProxyFormAction = "/settings/proxies/" + strconv.FormatInt(existing.ID, 10)
		page.ProxyTestAction = page.ProxyFormAction + "/test"
	}
	s.render(w, "settings_proxies", status, page)
}

func truncateDetail(value string) string {
	return model.TruncateText(value, 256)
}

func (s *Server) handleProxyCreate(w http.ResponseWriter, r *http.Request, auth model.AuthInfo) {
	if !s.authorizedPost(w, r, auth) {
		return
	}
	values := parseProxyForm(r)
	proxy, password, err := s.proxyFromValues(values, nil)
	if err != nil {
		s.renderSettingsFormFailure(w, r, auth, values, 0, err, "create proxy")
		return
	}
	passwordValue := ""
	if password != nil {
		passwordValue = *password
	}
	if _, err := s.store.CreateProxy(r.Context(), proxy, passwordValue, s.now().UTC()); err != nil {
		if errors.Is(err, store.ErrProxyNameTaken) {
			s.renderSettingsError(w, r, auth, values, 0, "error.proxyNameTaken")
			return
		}
		s.log.Error("create proxy", "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	http.Redirect(w, r, "/settings/proxies?notice=proxy_created", http.StatusSeeOther)
}

func (s *Server) handleProxyUpdate(w http.ResponseWriter, r *http.Request, auth model.AuthInfo) {
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "error.proxyNotFound")
		return
	}
	if !s.authorizedPost(w, r, auth) {
		return
	}
	existing, err := s.store.ProxyByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.renderError(w, r, http.StatusNotFound, "error.proxyNotFound")
		return
	}
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	values := parseProxyForm(r)
	proxy, password, err := s.proxyFromValues(values, &existing)
	if err != nil {
		s.renderSettingsFormFailure(w, r, auth, values, id, err, "update proxy")
		return
	}
	if err := s.store.UpdateProxy(r.Context(), proxy, password, s.now().UTC()); err != nil {
		if errors.Is(err, store.ErrProxyNameTaken) {
			s.renderSettingsError(w, r, auth, values, id, "error.proxyNameTaken")
			return
		}
		s.log.Error("update proxy", "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	http.Redirect(w, r, "/settings/proxies?notice=proxy_updated", http.StatusSeeOther)
}

func (s *Server) handleProxyDelete(w http.ResponseWriter, r *http.Request, auth model.AuthInfo) {
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "error.proxyNotFound")
		return
	}
	if !s.authorizedPost(w, r, auth) {
		return
	}
	if err := s.store.DeleteProxy(r.Context(), id); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.log.Error("delete proxy", "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	http.Redirect(w, r, "/settings/proxies?notice=proxy_deleted", http.StatusSeeOther)
}

func (s *Server) prepareProxyPassword(values *proxyFormValues) error {
	if values.Password == "" {
		return nil
	}
	encrypted, err := s.cipher.EncryptWithPurpose(proxyFormPurpose, values.Password)
	if err != nil {
		return err
	}
	values.Password = ""
	values.PasswordCiphertext = encrypted
	return nil
}

const proxyFormPurpose = "proxy-form"

func (s *Server) proxyFormPassword(ciphertext string) (string, error) {
	return s.cipher.DecryptWithPurpose(proxyFormPurpose, ciphertext)
}

func (s *Server) proxyFromValues(values proxyFormValues, existing *model.Proxy) (model.Proxy, *string, error) {
	proxy := model.Proxy{
		Name:     strings.TrimSpace(values.Name),
		Type:     values.Type,
		Address:  strings.TrimSpace(values.Address),
		Username: values.Username,
	}
	endpointUnchanged := false
	if existing != nil {
		proxy.ID = existing.ID
		proxy.CreatedAt = existing.CreatedAt
		proxy.PasswordEnc = existing.PasswordEnc
		endpointUnchanged = proxyEndpointUnchanged(*existing, values.Type, strings.TrimSpace(values.Address), values.Username)
		if !endpointUnchanged && values.Password == "" && values.PasswordCiphertext == "" && existing.PasswordEnc != "" {
			return model.Proxy{}, nil, newFormError("error.proxyPasswordRequired")
		}
	}
	var newPassword *string
	if values.Password != "" {
		password := values.Password
		newPassword = &password
	} else if values.PasswordCiphertext != "" {
		if existing != nil && !endpointUnchanged && values.PasswordCiphertext == existing.PasswordEnc {
			return model.Proxy{}, nil, newFormError("error.proxyPasswordRequired")
		}
		password, err := s.proxyFormPassword(values.PasswordCiphertext)
		if err != nil {
			return model.Proxy{}, nil, newFormError("error.invalidRequest")
		}
		newPassword = &password
	} else if existing == nil {
		empty := ""
		newPassword = &empty
	}
	if err := proxy.Validate(); err != nil {
		return model.Proxy{}, nil, newFormError(proxyValidationKey(err))
	}
	return proxy, newPassword, nil
}

func proxyEndpointUnchanged(existing model.Proxy, proxyType model.ProxyType, address, username string) bool {
	return existing.Type == proxyType &&
		strings.TrimSpace(existing.Address) == address &&
		existing.Username == username
}

func parseProxyForm(r *http.Request) proxyFormValues {
	return proxyFormValues{
		Name:               strings.TrimSpace(r.PostFormValue("name")),
		Type:               model.ProxyType(r.PostFormValue("type")),
		Address:            strings.TrimSpace(r.PostFormValue("address")),
		Username:           strings.TrimSpace(r.PostFormValue("username")),
		Password:           r.PostFormValue("password"),
		PasswordCiphertext: r.PostFormValue("password_ciphertext"),
	}
}

func proxyValidationKey(err error) string {
	switch {
	case errors.Is(err, model.ErrProxyName):
		return "error.proxyName"
	case errors.Is(err, model.ErrProxyType):
		return "error.proxyType"
	case errors.Is(err, model.ErrProxyAddress):
		return "error.proxyAddress"
	default:
		return "error.invalidRequest"
	}
}

func (s *Server) renderSettingsFormFailure(w http.ResponseWriter, r *http.Request, auth model.AuthInfo, values proxyFormValues, editingID int64, err error, action string) {
	if key, ok := formFailureKey(err); ok {
		s.renderSettingsError(w, r, auth, values, editingID, key)
		return
	}
	s.log.Error(action, "proxy_id", editingID, "error", err)
	s.renderError(w, r, http.StatusInternalServerError, "error.internal")
}

func (s *Server) renderSettingsError(w http.ResponseWriter, r *http.Request, auth model.AuthInfo, values proxyFormValues, editingID int64, errorKey string) {
	page, err := s.loadProxySettingsPage(r, auth)
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	if err := s.prepareProxyPassword(&values); err != nil {
		s.renderError(w, r, http.StatusInternalServerError, "error.internal")
		return
	}
	page.ProxyFormOpen = true
	page.ProxyFormEdit = editingID > 0
	page.ProxyForm = values
	if editingID > 0 {
		page.ProxyFormAction = "/settings/proxies/" + strconv.FormatInt(editingID, 10)
		page.ProxyTestAction = page.ProxyFormAction + "/test"
	}
	page.Error = page.I18n.T(errorKey)
	s.render(w, "settings_proxies", http.StatusBadRequest, page)
}
