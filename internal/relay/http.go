package relay

import (
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"math"
	"net/http"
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
	mux.HandleFunc("POST "+proto.PathPair, s.forward(proto.AdminPathPair))
	mux.HandleFunc("POST "+proto.PathRenew, s.forward(proto.AdminPathRenew))
	return mux
}

func (s *Server) internalHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+proto.PathHealth, health)
	mux.HandleFunc("GET "+proto.PathInternalStatus, s.authorize(s.status))
	mux.HandleFunc("POST "+proto.PathInternalRevoke, s.authorize(s.revoke))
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
	skew := int64(proto.MaxClockSkew / time.Second)
	if err != nil || timestamp < now.Unix()-skew || timestamp > now.Unix()+skew {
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
	result, err := s.claim(ctx, id, instance, connectedAt, localInstance)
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
		group = &tunnelSessions{instance: instance}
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

func (s *Server) forward(path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			proto.WriteError(w, http.StatusBadRequest, proto.ErrBadRequest, "could not read body within 64 KiB")
			return
		}
		request, err := http.NewRequestWithContext(r.Context(), http.MethodPost, s.adminURL+path, bytes.NewReader(body))
		if err != nil {
			proto.WriteError(w, http.StatusBadGateway, proto.ErrUnavailable, "Admin unavailable")
			return
		}
		request.Header.Set("Authorization", "Bearer "+s.token)
		if contentType := r.Header.Get("Content-Type"); contentType != "" {
			request.Header.Set("Content-Type", contentType)
		}
		response, err := s.admin.Do(request)
		if err != nil {
			proto.WriteError(w, http.StatusBadGateway, proto.ErrUnavailable, "Admin unavailable")
			return
		}
		defer response.Body.Close()
		for _, header := range response.Header.Values("Connection") {
			for _, nominated := range strings.Split(header, ",") {
				response.Header.Del(strings.TrimSpace(nominated))
			}
		}
		for _, header := range []string{"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection", "TE", "Trailer", "Transfer-Encoding", "Upgrade"} {
			response.Header.Del(header)
		}
		for header, values := range response.Header {
			w.Header()[header] = values
		}
		w.WriteHeader(response.StatusCode)
		if _, err := io.Copy(w, response.Body); err != nil {
			panic(http.ErrAbortHandler)
		}
	}
}

func (s *Server) authorize(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.token)) != 1 {
			proto.WriteError(w, http.StatusUnauthorized, proto.ErrUnauthorized, "invalid service authorization")
			return
		}
		next(w, r)
	}
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	ids := r.URL.Query()["id"]
	if len(ids) > 100 {
		proto.WriteError(w, http.StatusBadRequest, proto.ErrBadRequest, "at most 100 tunnel ids are allowed")
		return
	}
	for _, id := range ids {
		if !proto.ConnectIDPattern.MatchString(id) {
			proto.WriteError(w, http.StatusBadRequest, proto.ErrBadRequest, "invalid tunnel id")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), redisTimeout)
	defer cancel()
	response := proto.StatusResponse{Tunnels: make(map[string]proto.TunnelStatus)}
	for _, id := range ids {
		if _, seen := response.Tunnels[id]; seen {
			continue
		}
		replicas, err := s.liveReplicas(ctx, id)
		if err != nil {
			proto.WriteError(w, http.StatusServiceUnavailable, proto.ErrUnavailable, "registry unavailable")
			return
		}
		state := proto.TunnelStatus{Online: len(replicas) != 0, Sessions: len(replicas)}
		earliest := int64(math.MaxInt64)
		for _, connected := range replicas {
			earliest = min(earliest, connected)
		}
		if state.Online {
			state.ConnectedAt = time.Unix(earliest, 0).UTC().Format(time.RFC3339)
		}
		response.Tunnels[id] = state
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	var request proto.RevokeRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	if err := decoder.Decode(&request); err != nil || !proto.ConnectIDPattern.MatchString(request.ConnectID) ||
		request.TTLSeconds <= 0 || int64(request.TTLSeconds) > math.MaxInt64/int64(time.Second) ||
		decoder.Decode(new(any)) != io.EOF {
		proto.WriteError(w, http.StatusBadRequest, proto.ErrBadRequest, "invalid revocation request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), redisTimeout)
	defer cancel()
	_, err := s.redis.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.Set(ctx, revokedKey(request.ConnectID), "1", time.Duration(request.TTLSeconds)*time.Second)
		pipe.Publish(ctx, revokeChannel, request.ConnectID)
		return nil
	})
	if err != nil {
		proto.WriteError(w, http.StatusServiceUnavailable, proto.ErrUnavailable, "registry unavailable")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
