package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	keyEngineJobs  = "engine:jobs"  // list of EngineJob; the oldest is on the right
	keyEngineAlive = "engine:alive" // exists while there is a worker

	engineAliveFor = 5 * time.Second // after the last EngineBeat
)

// EngineJob asks for the computer's next move in a game.
type EngineJob struct {
	GameID string   `json:"game_id"`
	UserID string   `json:"user_id"` // the computer's account, which tells the level
	Moves  []string `json:"moves"`   // so far, in UCI notation
}

// pushJob adds a job unless the same one is waiting already. Without this, a
// long queue would grow even longer when servers ask again.
var pushJob = redis.NewScript(`
if not redis.call('LPOS', KEYS[1], ARGV[1]) then
	redis.call('LPUSH', KEYS[1], ARGV[1])
end
return 'ok'
`)

// PushJob queues a job for the engine workers. Asking for the same move again
// is safe.
func (l *Live) PushJob(ctx context.Context, j EngineJob) error {
	data, err := json.Marshal(j)
	if err == nil {
		err = pushJob.Run(ctx, l.rdb, []string{keyEngineJobs}, data).Err()
	}
	if err != nil {
		return fmt.Errorf("push engine job: %w", err)
	}
	return nil
}

// NextJob waits up to a second for a job. It drops jobs that are out of date:
// the game is over or has moved on.
func (l *Live) NextJob(ctx context.Context) (j EngineJob, ok bool, err error) {
	res, err := l.rdb.BRPop(ctx, time.Second, keyEngineJobs).Result()
	if errors.Is(err, redis.Nil) {
		return EngineJob{}, false, nil
	}
	if err != nil {
		return EngineJob{}, false, fmt.Errorf("next engine job: %w", err)
	}
	if err := json.Unmarshal([]byte(res[1]), &j); err != nil {
		return EngineJob{}, false, fmt.Errorf("next engine job: %w", err)
	}
	ply, err := l.rdb.HGet(ctx, keyGame(j.GameID), "ply").Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return EngineJob{}, false, fmt.Errorf("next engine job: %w", err)
	}
	return j, ply == strconv.Itoa(len(j.Moves)), nil
}

// PendingJobs returns the number of jobs that no worker has taken yet.
func (l *Live) PendingJobs(ctx context.Context) (int, error) {
	n, err := l.rdb.LLen(ctx, keyEngineJobs).Result()
	if err != nil {
		return 0, fmt.Errorf("pending engine jobs: %w", err)
	}
	return int(n), nil
}

// EngineBeat tells the servers that a worker is ready.
func (l *Live) EngineBeat(ctx context.Context) error {
	if err := l.rdb.Set(ctx, keyEngineAlive, l.me, engineAliveFor).Err(); err != nil {
		return fmt.Errorf("engine beat: %w", err)
	}
	return nil
}

// EngineAlive reports whether there is a worker.
func (l *Live) EngineAlive(ctx context.Context) (bool, error) {
	n, err := l.rdb.Exists(ctx, keyEngineAlive).Result()
	if err != nil {
		return false, fmt.Errorf("engine alive: %w", err)
	}
	return n > 0, nil
}
