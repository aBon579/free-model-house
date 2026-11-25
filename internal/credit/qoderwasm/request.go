package qoderwasm

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"unicode/utf8"
)

func PrepareRequest(ctx context.Context, userJSON []byte, machineID, version, host, path, method, body string, headers map[string]string) (req Request, err error) {
	if err = ctx.Err(); err != nil {
		return Request{}, err
	}
	defer func() {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if err != nil {
			req = Request{}
		}
	}()
	origin, err := validateHost(host)
	if err != nil {
		return Request{}, err
	}
	if len(userJSON) > 1<<20 || len(body) > 16<<20 || !utf8.ValidString(body) {
		return Request{}, errors.New("qoderwasm: input exceeds size limit")
	}
	var user userInfo
	if !utf8.Valid(userJSON) || json.Unmarshal(userJSON, &user) != nil || strings.TrimSpace(user.UID) == "" || strings.TrimSpace(user.SecurityOauthToken) == "" {
		return Request{}, errors.New("qoderwasm: invalid user JSON or missing uid/token")
	}
	for _, s := range []string{machineID, version} {
		if strings.TrimSpace(s) == "" || len(s) > 4096 || !utf8.ValidString(s) || strings.ContainsAny(s, "\r\n\x00") {
			return Request{}, errors.New("qoderwasm: invalid machine ID or version")
		}
	}
	u, parseErr := url.ParseRequestURI(path)
	if parseErr != nil || u.IsAbs() || u.Host != "" || u.Fragment != "" || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\r\n\x00") {
		return Request{}, errors.New("qoderwasm: invalid request path")
	}
	switch method {
	case "GET", "POST", "PUT", "PATCH", "DELETE":
	default:
		return Request{}, errors.New("qoderwasm: unsupported request method")
	}
	headerJSON := ""
	if headers != nil {
		encoded, marshalErr := json.Marshal(headers)
		if marshalErr != nil || len(encoded) > 64<<10 {
			return Request{}, errors.New("qoderwasm: invalid request headers")
		}
		for k, v := range headers {
			if !validHeaderName(k) || strings.ContainsAny(v, "\r\n\x00") {
				return Request{}, errors.New("qoderwasm: invalid request header")
			}
		}
		headerJSON = string(encoded)
	}

	bridge, closeRuntime, err := newWASMBridge(ctx)
	if err != nil {
		return Request{}, err
	}
	defer closeRuntime()
	canonicalUser, _ := json.Marshal(user)
	authJSON, err := bridge.stringResult("generate_runtime_auth_fields", nil, []string{string(canonicalUser)}, true)
	if err != nil {
		return Request{}, err
	}
	var auth authFields
	if json.Unmarshal([]byte(authJSON), &auth) != nil || auth.EncryptUserInfo == "" || auth.Key == "" {
		return Request{}, errors.New("qoderwasm: invalid authentication result")
	}
	tags := user.OrganizationTags
	if tags == nil {
		tags = []string{}
	}
	contextUser, _ := json.Marshal(struct {
		UID             string   `json:"uid"`
		EncryptUserInfo string   `json:"encrypt_user_info"`
		Key             string   `json:"key"`
		OrganizationID  string   `json:"organization_id"`
		Tags            []string `json:"organization_tags"`
		Policy          bool     `json:"data_policy_agreed"`
	}{user.UID, auth.EncryptUserInfo, auth.Key, user.OrganizationID, tags, user.DataPolicyAgreed})
	const metadata = `{"client_type":"5","business_product":"cli","business_type":"agent","scene":"assistant"}`
	contextPtr, err := bridge.pointerResult("qodercontext_new", nil, []string{machineID, version, string(contextUser), metadata})
	if err != nil {
		return Request{}, err
	}
	defer bridge.release("__wbg_qodercontext_free", uint64(contextPtr), 0)

	required := []string{origin, path, method, "auth"}
	pairs := make([][2]uint64, 0, 6)
	for _, input := range required {
		pair, e := bridge.input(input)
		if e != nil {
			return Request{}, e
		}
		pairs = append(pairs, [2]uint64{uint64(pair[0]), uint64(pair[1])})
	}
	for _, optional := range []string{body, headerJSON} {
		if optional == "" {
			pairs = append(pairs, [2]uint64{})
			continue
		}
		pair, e := bridge.input(optional)
		if e != nil {
			return Request{}, e
		}
		pairs = append(pairs, [2]uint64{uint64(pair[0]), uint64(pair[1])})
	}
	resultPtr, err := bridge.rawPointerResult("qodercontext_prepareRequest", []uint64{uint64(contextPtr)}, pairs)
	if err != nil {
		return Request{}, err
	}
	defer bridge.release("__wbg_requestresult_free", uint64(resultPtr), 0)
	args := []uint64{uint64(resultPtr)}
	if req.URL, err = bridge.stringResult("requestresult_url", args, nil, false); err != nil {
		return Request{}, err
	}
	if req.Body, err = bridge.optionalStringResult("requestresult_body", args); err != nil {
		return Request{}, err
	}
	if req.Headers, err = bridge.requestHeaders(resultPtr); err != nil {
		return Request{}, err
	}
	if err = validateRequest(req, origin, user.SecurityOauthToken); err != nil {
		return Request{}, err
	}
	return req, nil
}

func DecryptServerResponse(ctx context.Context, text string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(text) > 8<<20 || !utf8.ValidString(text) {
		return "", errors.New("qoderwasm: response exceeds size limit")
	}
	bridge, closeRuntime, err := newWASMBridge(ctx)
	if err != nil {
		return "", err
	}
	defer closeRuntime()
	return bridge.stringResult("decrypt_server_response", nil, []string{text}, true)
}
