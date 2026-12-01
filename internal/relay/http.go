package relay

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MarioJames/inferlink/internal/proto"
	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/redis/go-redis/v9"
)

const maxBody = 64 << 10

func health(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }

func (s *Server) publicHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+proto.PathHealth, health)
	mux.HandleFunc("GET "+proto.PathConnect, s.connect)
	mux.HandleFunc("POST "+proto.PathPair, s.pair)
	mux.HandleFunc("POST "+proto.PathRenew, s.renew)
	mux.HandleFunc("POST "+proto.PathUnpair, s.unpair)
	return mux
}

func (s *Server) internalHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+proto.PathHealth, health)
	mux.HandleFunc("POST "+proto.PathTunnels, s.authorize(s.createTunnel))
	mux.HandleFunc("GET "+proto.PathTunnels, s.authorize(s.status))
	mux.HandleFunc("POST "+proto.PathTunnels+"/{connectId}/pairing", s.authorize(s.rotatePairing))
	mux.HandleFunc("DELETE "+proto.PathTunnels+"/{connectId}", s.authorize(s.revoke))
	return mux
}

func (s *Server) connect(w http.ResponseWriter, r *http.Request) {
	certDER, err := base64.StdEncoding.DecodeString(r.Header.Get(proto.HeaderConnectCert))
	if err != nil {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrCertInvalid, "invalid tunnel certificate")
		return
	}
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrCertInvalid, "invalid tunnel certificate")
		return
	}
	now := time.Now()
	identity, err := proto.VerifyTunnelCert(cert, s.roots, s.domain, now)
	if err != nil {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrCertInvalid, "invalid tunnel certificate")
		return
	}
	timestamp, err := strconv.ParseInt(r.Header.Get(proto.HeaderConnectTimestamp), 10, 64)
	if err != nil || !withinClockSkew(now, timestamp) {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrClockSkew, "timestamp outside allowed window")
		return
	}
	id, instance := identity.ConnectID, r.Header.Get(proto.HeaderConnectInstance)
	signature, err := base64.StdEncoding.DecodeString(r.Header.Get(proto.HeaderConnectSignature))
	if err != nil || !proto.ValidInstance(instance) ||
		proto.VerifyECDSA(cert, proto.ConnectMessage(id, instance, timestamp), signature) != nil {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrSignatureInvalid, "invalid connect signature or instance")
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining || s.stopped {
		proto.WriteError(w, http.StatusServiceUnavailable, proto.ErrUnavailable, "relay is draining")
		return
	}
	group := s.tunnels[id]
	connectedAt := now.Unix()
	var localInstance string
	if group != nil {
		connectedAt = group.sessions[0].connectedAt
		localInstance = group.instance
	}
	ctx, cancel := context.WithTimeout(s.ctx, redisTimeout)
	defer cancel()
	fingerprint := proto.Fingerprint(cert.RawSubjectPublicKeyInfo)
	result, err := s.claim(ctx, id, instance, connectedAt, localInstance, fingerprint)
	switch {
	case err != nil:
		if group == nil {
			cleanup, cancel := context.WithTimeout(s.ctx, redisTimeout)
			s.remove(cleanup, id, instance)
			cancel()
		}
		proto.WriteError(w, http.StatusServiceUnavailable, proto.ErrUnavailable, "registry unavailable")
		return
	case result == registryRevoked:
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrRevoked, "tunnel is revoked")
		return
	case result == registryInvalid:
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrCertInvalid, "connector key is not registered")
		return
	case result == registryConflict:
		proto.WriteError(w, http.StatusConflict, proto.ErrConflict, "another connector instance is active")
		return
	}
	if !offersTunnelProtocol(r) {
		if group == nil {
			s.remove(ctx, id, instance)
		}
		proto.WriteError(w, http.StatusBadRequest, proto.ErrBadRequest, "tunnel WebSocket subprotocol required")
		return
	}
	socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols: []string{proto.WebSocketSubprotocol},
	})
	if err != nil {
		if group == nil {
			s.remove(ctx, id, instance)
		}
		return
	}
	session, err := yamux.Client(websocket.NetConn(s.ctx, socket, websocket.MessageBinary), yamuxConfig())
	if err != nil {
		_ = socket.CloseNow()
		if group == nil {
			s.remove(ctx, id, instance)
		}
		return
	}
	connected := &connectorSession{Session: session, socket: socket, connectedAt: now.Unix()}
	if group == nil {
		group = &tunnelSessions{instance: instance, fingerprint: fingerprint}
		s.tunnels[id] = group
	}
	group.sessions = append(group.sessions, connected)
	s.workers.Go(func() {
		<-session.CloseChan()
		s.forgetSession(id, connected)
	})
}

func offersTunnelProtocol(r *http.Request) bool {
	for _, value := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, protocol := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(protocol), proto.WebSocketSubprotocol) {
				return true
			}
		}
	}
	return false
}

var consumePairing = redis.NewScript(`
if redis.call("EXISTS", KEYS[3]) == 1 then return "REVOKED" end
if redis.call("HGET", KEYS[1], "owner") ~= ARGV[1] then return "PAIRING_INVALID" end
local key = redis.call("GET", KEYS[2])
if not key then return "PAIRING_EXPIRED" end
if key ~= ARGV[2] then return "PAIRING_INVALID" end
redis.call("HSET", KEYS[1], "fingerprint", ARGV[3])
redis.call("DEL", KEYS[2])
return ""
`)

func (s *Server) pair(w http.ResponseWriter, r *http.Request) {
	var input struct {
		proto.PairRequest
		Proof *string `json:"proof"`
	}
	if !decodeBody(w, r, &input) || input.TenantID == "" || input.CSR == "" || input.Proof == nil ||
		!proto.ConnectIDPattern.MatchString(input.ConnectID) {
		proto.WriteError(w, http.StatusBadRequest, proto.ErrBadRequest, "invalid pairing request")
		return
	}
	der, ok := strictBase64(input.CSR)
	if !ok {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrCertInvalid, "invalid CSR")
		return
	}
	id := input.ConnectID
	ctx, cancel := context.WithTimeout(r.Context(), redisTimeout)
	defer cancel()
	pipe := s.redis.TxPipeline()
	owner := pipe.HGet(ctx, tunnelKey(id), "owner")
	key := pipe.Get(ctx, pairingKey(id))
	revoked := pipe.Exists(ctx, revokedKey(id))
	if _, err := pipe.Exec(ctx); err != nil && err != redis.Nil {
		unavailable(w)
		return
	}
	switch {
	case revoked.Val() != 0:
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrRevoked, "tunnel is revoked")
		return
	case owner.Val() != input.TenantID:
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrPairingInvalid, "invalid pairing identity")
		return
	case key.Err() == redis.Nil:
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrPairingExpired, "pairing token expired or consumed")
		return
	}
	secret, err := hex.DecodeString(key.Val())
	if err != nil || len(secret) != sha256.Size {
		unavailable(w)
		return
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(der)
	proof, ok := strictBase64(*input.Proof)
	if !ok || !hmac.Equal(proof, mac.Sum(nil)) {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrPairingInvalid, "invalid pairing proof")
		return
	}
	csr := parseCSR(der)
	if csr == nil {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrCertInvalid, "invalid CSR")
		return
	}
	issued, err := s.issuer.issue(id, owner.Val(), s.domain, csr)
	if err != nil {
		unavailable(w)
		return
	}
	code, err := consumePairing.Run(ctx, s.redis, []string{tunnelKey(id), pairingKey(id), revokedKey(id)},
		owner.Val(), key.Val(), issued.Fingerprint).Text()
	switch {
	case err != nil:
		unavailable(w)
	case code != "":
		proto.WriteError(w, http.StatusUnauthorized, code, "pairing token or tunnel is no longer active")
	default:
		writeJSON(w, http.StatusOK, issued)
	}
}

func (s *Server) renew(w http.ResponseWriter, r *http.Request) {
	var input struct {
		proto.RenewRequest
		Timestamp *int64 `json:"timestamp"`
	}
	if !decodeBody(w, r, &input) || input.Certificate == "" || input.CSR == "" || input.Signature == "" ||
		input.Timestamp == nil {
		proto.WriteError(w, http.StatusBadRequest, proto.ErrBadRequest, "invalid renewal request")
		return
	}
	certDER, certOK := strictBase64(input.Certificate)
	csrDER, csrOK := strictBase64(input.CSR)
	leaf, err := x509.ParseCertificate(certDER)
	now := time.Now()
	if !certOK || !csrOK || err != nil || leaf.IsCA || !slices.Contains(leaf.ExtKeyUsage, x509.ExtKeyUsageClientAuth) ||
		now.Before(s.issuer.ca.NotBefore) || now.After(s.issuer.ca.NotAfter) || !now.Before(leaf.NotAfter.Add(proto.RenewGrace)) {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrCertInvalid, "invalid renewal certificate or CSR")
		return
	}
	identity, err := proto.VerifyTunnelCert(leaf, s.roots, s.domain, minTime(now, leaf.NotAfter))
	pub, p256 := leaf.PublicKey.(*ecdsa.PublicKey)
	if err != nil || !p256 || pub.Curve != elliptic.P256() {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrCertInvalid, "invalid renewal certificate")
		return
	}
	if !withinClockSkew(now, *input.Timestamp) {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrClockSkew, "timestamp outside allowed window")
		return
	}
	signature, ok := strictBase64(input.Signature)
	id := identity.ConnectID
	if !ok || proto.VerifyECDSA(leaf, proto.RenewMessage(id, *input.Timestamp, csrDER), signature) != nil {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrSignatureInvalid, "invalid renewal signature")
		return
	}
	csr := parseCSR(csrDER)
	if csr == nil || !bytes.Equal(csr.RawSubjectPublicKeyInfo, leaf.RawSubjectPublicKeyInfo) {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrCertInvalid, "renewal CSR must use the same key")
		return
	}
	issued, err := s.issuer.issue(id, identity.TenantID, s.domain, csr)
	if err != nil {
		unavailable(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), redisTimeout)
	defer cancel()
	owner, fingerprint, blocked, err := s.tunnelIdentity(ctx, id)
	switch {
	case err != nil:
		unavailable(w)
	case blocked:
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrRevoked, "tunnel is revoked")
	case owner != identity.TenantID || fingerprint != issued.Fingerprint:
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrTunnelNotFound, "connector key is not registered")
	default:
		writeJSON(w, http.StatusOK, issued)
	}
}

var unpairTunnel = redis.NewScript(`
if redis.call("EXISTS", KEYS[3]) == 1 then return "REVOKED" end
if redis.call("HGET", KEYS[1], "owner") ~= ARGV[1] then return "TUNNEL_NOT_FOUND" end
if redis.call("HGET", KEYS[1], "fingerprint") ~= ARGV[2] then return "TUNNEL_NOT_FOUND" end
redis.call("HDEL", KEYS[1], "fingerprint")
redis.call("DEL", KEYS[2])
redis.call("PUBLISH", ARGV[3], ARGV[4])
return ""
`)

func (s *Server) unpair(w http.ResponseWriter, r *http.Request) {
	var input struct {
		proto.UnpairRequest
		Timestamp *int64 `json:"timestamp"`
	}
	if !decodeBody(w, r, &input) || input.Certificate == "" || input.Signature == "" || input.Timestamp == nil {
		proto.WriteError(w, http.StatusBadRequest, proto.ErrBadRequest, "invalid unpair request")
		return
	}
	certDER, certOK := strictBase64(input.Certificate)
	leaf, err := x509.ParseCertificate(certDER)
	now := time.Now()
	if !certOK || err != nil || leaf.IsCA || !slices.Contains(leaf.ExtKeyUsage, x509.ExtKeyUsageClientAuth) ||
		now.Before(s.issuer.ca.NotBefore) || now.After(s.issuer.ca.NotAfter) || !now.Before(leaf.NotAfter.Add(proto.RenewGrace)) {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrCertInvalid, "invalid unpair certificate")
		return
	}
	identity, err := proto.VerifyTunnelCert(leaf, s.roots, s.domain, minTime(now, leaf.NotAfter))
	pub, p256 := leaf.PublicKey.(*ecdsa.PublicKey)
	if err != nil || !p256 || pub.Curve != elliptic.P256() {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrCertInvalid, "invalid unpair certificate")
		return
	}
	if !withinClockSkew(now, *input.Timestamp) {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrClockSkew, "timestamp outside allowed window")
		return
	}
	signature, ok := strictBase64(input.Signature)
	id := identity.ConnectID
	if !ok || proto.VerifyECDSA(leaf, proto.UnpairMessage(id, *input.Timestamp), signature) != nil {
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrSignatureInvalid, "invalid unpair signature")
		return
	}
	fingerprint := proto.Fingerprint(leaf.RawSubjectPublicKeyInfo)
	ctx, cancel := context.WithTimeout(r.Context(), redisTimeout)
	defer cancel()
	code, err := unpairTunnel.Run(ctx, s.redis, []string{tunnelKey(id), connKey(id), revokedKey(id)},
		identity.TenantID, fingerprint, revokeChannel, id).Text()
	switch {
	case err != nil:
		unavailable(w)
	case code == proto.ErrRevoked:
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrRevoked, "tunnel is revoked")
	case code != "":
		proto.WriteError(w, http.StatusUnauthorized, proto.ErrTunnelNotFound, "connector key is not registered")
	default:
		s.revokeLocal(id)
		w.WriteHeader(http.StatusNoContent)
	}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func withinClockSkew(now time.Time, timestamp int64) bool {
	skew := int64(proto.MaxClockSkew / time.Second)
	return timestamp >= now.Unix()-skew && timestamp <= now.Unix()+skew
}

func (s *Server) tunnelIdentity(ctx context.Context, id string) (owner, fingerprint string, revoked bool, err error) {
	pipe := s.redis.TxPipeline()
	row := pipe.HGetAll(ctx, tunnelKey(id))
	blocked := pipe.Exists(ctx, revokedKey(id))
	_, err = pipe.Exec(ctx)
	return row.Val()["owner"], row.Val()["fingerprint"], blocked.Val() != 0, err
}
