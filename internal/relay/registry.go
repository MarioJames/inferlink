package relay

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	revokeChannel = "il:revoke"
	staleSeconds  = 30
)

func connKey(id string) string    { return "il:conn:" + id }
func revokedKey(id string) string { return "il:revoked:" + id }

type registryResult int

const (
	registryOK registryResult = iota
	registryRevoked
	registryConflict
	registryInvalid
)

// Check revocation and conflict in the same Redis operation that reserves the
// field. Otherwise two simultaneous upgrades could admit different instances.
var claimField = redis.NewScript(`
if redis.call("EXISTS", KEYS[2]) == 1 then return 1 end
if redis.call("HGET", KEYS[3], "fingerprint") ~= ARGV[7] then return 3 end
if ARGV[6] ~= "" and ARGV[6] ~= ARGV[2] then return 2 end
local values = redis.call("HVALS", KEYS[1])
local cutoff = tonumber(ARGV[4]) - tonumber(ARGV[5])
for _, value in ipairs(values) do
    local instance, connected, seen = string.match(value, "^([^|]+)|(%-?%d+)|(%-?%d+)$")
    if instance and tonumber(seen) >= cutoff and instance ~= ARGV[2] then
        return 2
    end
end
redis.call("HSET", KEYS[1], ARGV[1], ARGV[2] .. "|" .. ARGV[3] .. "|" .. ARGV[4])
redis.call("EXPIRE", KEYS[1], 60)
return 0
`)

var removeField = redis.NewScript(`
local value = redis.call("HGET", KEYS[1], ARGV[1])
if value and string.sub(value, 1, #ARGV[2] + 1) == ARGV[2] .. "|" then
    return redis.call("HDEL", KEYS[1], ARGV[1])
end
return 0
`)

func (s *Server) claim(ctx context.Context, id, instance string, connectedAt int64, localInstance, fingerprint string) (registryResult, error) {
	result, err := claimField.Run(ctx, s.redis, []string{connKey(id), revokedKey(id), tunnelKey(id)},
		s.peerAddr, instance, connectedAt, time.Now().Unix(), staleSeconds, localInstance, fingerprint).Int()
	return registryResult(result), err
}

func (s *Server) remove(ctx context.Context, id, instance string) {
	if err := removeField.Run(ctx, s.redis, []string{connKey(id)}, s.peerAddr, instance).Err(); err != nil {
		s.log.Warn("could not remove registry field", "connectId", id)
	}
}

// withdrawRegistry is called with mu held so refresh and connect cannot re-add
// a field once the server starts draining.
func (s *Server) withdrawRegistry(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, redisTimeout)
	defer cancel()
	_, err := s.redis.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for id, group := range s.tunnels {
			removeField.Eval(ctx, pipe, []string{connKey(id)}, s.peerAddr, group.instance)
		}
		return nil
	})
	if err != nil {
		s.log.Warn("could not withdraw relay registry fields")
	}
}

func (s *Server) liveReplicas(ctx context.Context, id string) (map[string]int64, error) {
	fields, err := s.redis.HGetAll(ctx, connKey(id)).Result()
	if err != nil {
		return nil, err
	}
	return liveFields(fields), nil
}

func liveFields(fields map[string]string) map[string]int64 {
	cutoff := time.Now().Unix() - staleSeconds
	live := make(map[string]int64, len(fields))
	for peer, value := range fields {
		parts := strings.Split(value, "|")
		if len(parts) != 3 || parts[0] == "" {
			continue
		}
		connected, connectedErr := strconv.ParseInt(parts[1], 10, 64)
		seen, seenErr := strconv.ParseInt(parts[2], 10, 64)
		if connectedErr == nil && seenErr == nil && seen >= cutoff {
			live[peer] = connected
		}
	}
	return live
}

func (s *Server) maintainRegistry(sub *redis.PubSub) {
	defer sub.Close()
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	messages := sub.Channel()
	for {
		select {
		case <-s.ctx.Done():
			return
		case msg, ok := <-messages:
			if !ok {
				return
			}
			s.revokeLocal(msg.Payload)
		case <-ticker.C:
			s.refreshRegistry()
		}
	}
}

func (s *Server) revokeLocal(id string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	group := s.tunnels[id]
	if group != nil {
		delete(s.tunnels, id)
		ctx, cancel := context.WithTimeout(s.ctx, redisTimeout)
		s.remove(ctx, id, group.instance)
		cancel()
	}
	s.mu.Unlock()
	if group != nil {
		for _, session := range group.sessions {
			session.close()
		}
	}
}

func (s *Server) refreshRegistry() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, redisTimeout)
	defer cancel()
	var invalid []*connectorSession
	for id, group := range s.tunnels {
		if s.draining {
			// Even after withdrawal, a missed Pub/Sub message must not
			// leave a revoked draining session available locally.
			blocked, err := s.redis.Exists(ctx, revokedKey(id)).Result()
			if err == nil && blocked != 0 {
				delete(s.tunnels, id)
				invalid = append(invalid, group.sessions...)
			}
			continue
		}
		result, err := s.claim(ctx, id, group.instance, group.sessions[0].connectedAt, group.instance, group.fingerprint)
		if err != nil {
			s.log.Warn("could not refresh registry", "connectId", id)
			continue
		}
		if result != registryOK {
			delete(s.tunnels, id)
			s.remove(ctx, id, group.instance)
			invalid = append(invalid, group.sessions...)
		}
	}
	s.mu.Unlock()
	for _, session := range invalid {
		session.close()
	}
}

func (s *Server) forgetSession(id string, session *connectorSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	group := s.tunnels[id]
	if group == nil {
		return
	}
	for index, candidate := range group.sessions {
		if candidate != session {
			continue
		}
		group.sessions = append(group.sessions[:index], group.sessions[index+1:]...)
		ctx, cancel := context.WithTimeout(s.ctx, redisTimeout)
		defer cancel()
		if len(group.sessions) == 0 {
			delete(s.tunnels, id)
			s.remove(ctx, id, group.instance)
		} else if index == 0 && !s.draining && !s.stopped {
			if _, err := s.claim(ctx, id, group.instance, group.sessions[0].connectedAt, group.instance, group.fingerprint); err != nil {
				s.log.Warn("could not update registry field", "connectId", id)
			}
		}
		return
	}
}
