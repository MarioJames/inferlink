package relay

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/MarioJames/inferlink/internal/proto"
	"github.com/redis/go-redis/v9"
)

const pairingLifetime = 30 * time.Minute

func tunnelKey(id string) string  { return "il:tunnel:" + id }
func pairingKey(id string) string { return "il:pairing:" + id }

// Reserve the ID and store the first token atomically. Rotating the token
// changes only the pairing key, so a paired connector can remain online.
var storePairing = redis.NewScript(`
if redis.call("EXISTS", KEYS[3]) == 1 then return 0 end
if ARGV[1] ~= "" then
    if redis.call("EXISTS", KEYS[1]) == 1 then return 0 end
    redis.call("HSET", KEYS[1], "owner", ARGV[1])
elseif redis.call("EXISTS", KEYS[1]) == 0 then
    return 0
end
redis.call("SET", KEYS[2], ARGV[2], "PXAT", ARGV[3])
return 1
`)

var revokeTunnel = redis.NewScript(`
if redis.call("EXISTS", KEYS[1]) == 0 then return 0 end
redis.call("SET", KEYS[2], "1")
redis.call("DEL", KEYS[3], KEYS[4])
redis.call("PUBLISH", ARGV[1], ARGV[2])
return 1
`)

type pairingResponse struct {
	ServerURL      string `json:"serverUrl"`
	Token          string `json:"token"`
	TokenExpiresAt string `json:"tokenExpiresAt"`
}

func (s *Server) authorize(next http.HandlerFunc) http.HandlerFunc {
	expected := sha256.Sum256([]byte("Bearer " + s.token))
	return func(w http.ResponseWriter, r *http.Request) {
		actual := sha256.Sum256([]byte(r.Header.Get("Authorization")))
		if subtle.ConstantTimeCompare(actual[:], expected[:]) != 1 {
			proto.WriteError(w, http.StatusUnauthorized, proto.ErrUnauthorized, "invalid management authorization")
			return
		}
		next(w, r)
	}
}

func decodeBody(w http.ResponseWriter, r *http.Request, request any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	return decoder.Decode(request) == nil && decoder.Decode(new(any)) == io.EOF
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func unavailable(w http.ResponseWriter) {
	proto.WriteError(w, http.StatusServiceUnavailable, proto.ErrUnavailable, "relay storage or signing unavailable")
}

func (s *Server) issuePairing(ctx context.Context, id, owner, createOwner string) (pairingResponse, bool, error) {
	var entropy [32]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return pairingResponse{}, false, err
	}
	secret := base64.RawURLEncoding.EncodeToString(entropy[:])
	expires := time.Now().UTC().Add(pairingLifetime).Truncate(time.Millisecond)
	result, err := storePairing.Run(ctx, s.redis, []string{tunnelKey(id), pairingKey(id), revokedKey(id)},
		createOwner, hex.EncodeToString(proto.PairingKey(secret)), expires.UnixMilli()).Int()
	token := proto.TokenPrefix + "." + base64.RawURLEncoding.EncodeToString([]byte(owner)) + "." + id + "." + secret
	return pairingResponse{s.serverURL, token, expires.Format(time.RFC3339Nano)}, result == 1, err
}

func (s *Server) createTunnel(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Owner string `json:"owner"`
	}
	if !decodeBody(w, r, &input) || input.Owner == "" {
		proto.WriteError(w, http.StatusBadRequest, proto.ErrBadRequest, "owner is required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), redisTimeout)
	defer cancel()
	limit := big.NewInt(4_738_381_338_321_616_896) // 36^12
	for {
		number, err := rand.Int(rand.Reader, limit)
		if err != nil {
			unavailable(w)
			return
		}
		digits := number.Text(36)
		id := strings.Repeat("0", 12-len(digits)) + digits
		pairing, saved, err := s.issuePairing(ctx, id, input.Owner, input.Owner)
		if err != nil {
			unavailable(w)
			return
		}
		if saved {
			writeJSON(w, http.StatusCreated, struct {
				ConnectID string `json:"connectId"`
				BaseURL   string `json:"baseURL"`
				pairingResponse
			}{id, "https://" + id + s.baseURLSuffix, pairing})
			return
		}
	}
}

func managementID(w http.ResponseWriter, r *http.Request) string {
	id := r.PathValue("connectId")
	if !proto.ConnectIDPattern.MatchString(id) {
		proto.WriteError(w, http.StatusBadRequest, proto.ErrBadRequest, "invalid tunnel id")
		return ""
	}
	return id
}

func notFound(w http.ResponseWriter) {
	proto.WriteError(w, http.StatusNotFound, proto.ErrTunnelNotFound, "tunnel not found")
}

func (s *Server) rotatePairing(w http.ResponseWriter, r *http.Request) {
	id := managementID(w, r)
	if id == "" {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), redisTimeout)
	defer cancel()
	owner, err := s.redis.HGet(ctx, tunnelKey(id), "owner").Result()
	if err == redis.Nil {
		notFound(w)
		return
	}
	if err != nil {
		unavailable(w)
		return
	}
	pairing, saved, err := s.issuePairing(ctx, id, owner, "")
	switch {
	case err != nil:
		unavailable(w)
	case !saved:
		notFound(w)
	default:
		writeJSON(w, http.StatusOK, pairing)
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
		pipe := s.redis.TxPipeline()
		fingerprint := pipe.HGet(ctx, tunnelKey(id), "fingerprint")
		revoked := pipe.Exists(ctx, revokedKey(id))
		fields := pipe.HGetAll(ctx, connKey(id))
		if _, err := pipe.Exec(ctx); err != nil && err != redis.Nil {
			unavailable(w)
			return
		}
		state := proto.TunnelStatus{Paired: fingerprint.Val() != ""}
		if revoked.Val() == 0 {
			replicas := liveFields(fields.Val())
			state.Online, state.Sessions = len(replicas) != 0, len(replicas)
			var earliest int64
			for _, connected := range replicas {
				if earliest == 0 || connected < earliest {
					earliest = connected
				}
			}
			if state.Online {
				state.ConnectedAt = time.Unix(earliest, 0).UTC().Format(time.RFC3339)
			}
		}
		response.Tunnels[id] = state
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	id := managementID(w, r)
	if id == "" {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), redisTimeout)
	defer cancel()
	found, err := revokeTunnel.Run(ctx, s.redis, []string{tunnelKey(id), revokedKey(id), pairingKey(id), connKey(id)}, revokeChannel, id).Int()
	switch {
	case err != nil:
		unavailable(w)
	case found == 0:
		notFound(w)
	default:
		s.revokeLocal(id)
		w.WriteHeader(http.StatusNoContent)
	}
}
