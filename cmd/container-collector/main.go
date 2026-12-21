package main

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const dataDir = "/data"
const cgroupDir = "/host-cgroup"

var dockerGroup = regexp.MustCompile(`^docker-([a-f0-9]{64})\.scope$`)
var containerID = regexp.MustCompile(`^[a-f0-9]{64}$`)

type config struct {
	Interval int  `json:"interval"`
	Days     int  `json:"days"`
	DiskIO   bool `json:"diskIO"`
}

type sample struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Started     string  `json:"started"`
	Time        int64   `json:"time"`
	CPU         float64 `json:"cpu"`
	Memory      int64   `json:"memory"`
	MemoryLimit int64   `json:"memoryLimit"`
	DiskRead    int64   `json:"diskRead"`
	DiskWrite   int64   `json:"diskWrite"`
	NetRX       int64   `json:"netRx"`
	NetTX       int64   `json:"netTx"`
	Throttled   int64   `json:"throttled"`
	OOMKills    int64   `json:"oomKills"`
}

type counters struct {
	at    time.Time
	usage int64
	inode string
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	if len(os.Args) == 5 && os.Args[1] == "configure" {
		interval, _ := strconv.Atoi(os.Args[2])
		days, _ := strconv.Atoi(os.Args[3])
		disk, err := strconv.ParseBool(os.Args[4])
		if err != nil || interval < 10 || interval > 3600 || days < 1 || days > 365 {
			return errors.New("expected interval 10–3600 seconds and retention 1–365 days")
		}
		return saveConfig(config{interval, days, disk})
	}
	dsn := "file:" + dataDir + "/metrics.db?_pragma=busy_timeout(3000)"
	if len(os.Args) > 1 {
		dsn += "&mode=ro"
	} else {
		dsn += "&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if len(os.Args) > 1 {
		return query(db, os.Args[1:])
	}
	if _, err := os.Stat(filepath.Join(cgroupDir, "cgroup.controllers")); err != nil {
		return fmt.Errorf("Linux Docker with cgroup v2 is required: %w", err)
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS samples (
		id TEXT NOT NULL, ts INTEGER NOT NULL, generation TEXT NOT NULL,
		cpu REAL NOT NULL, memory INTEGER NOT NULL, memory_limit INTEGER NOT NULL,
		disk_read INTEGER NOT NULL, disk_write INTEGER NOT NULL, throttled INTEGER NOT NULL, oom_kills INTEGER NOT NULL,
		PRIMARY KEY(id, ts)
	) WITHOUT ROWID;
	CREATE INDEX IF NOT EXISTS samples_time ON samples(ts);
	CREATE TABLE IF NOT EXISTS latest (
		id TEXT PRIMARY KEY, ts INTEGER NOT NULL
	) WITHOUT ROWID;`); err != nil {
		return err
	}
	previous := map[string]counters{}
	var pruned time.Time
	for {
		cfg := readConfig()
		now := time.Now()
		next, err := collect(db, now, previous, cfg.DiskIO)
		if err != nil {
			log.Print(err)
		} else {
			previous = next
		}
		if now.Sub(pruned) >= time.Hour {
			if err := prune(db, now.Add(-time.Duration(cfg.Days)*24*time.Hour).UnixMilli()); err != nil {
				log.Print(err)
			} else {
				pruned = now
			}
		}
		time.Sleep(time.Until(now.Add(time.Duration(cfg.Interval) * time.Second)))
	}
}

func readConfig() config {
	cfg := config{60, 60, false}
	if raw, err := os.ReadFile(filepath.Join(dataDir, "config.json")); err == nil {
		var stored config
		if json.Unmarshal(raw, &stored) == nil && stored.Interval >= 10 && stored.Interval <= 3600 &&
			stored.Days >= 1 && stored.Days <= 365 {
			cfg = stored
		}
	}
	return cfg
}

func saveConfig(cfg config) error {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(dataDir, "config-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(raw)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dataDir, "config.json"))
}

func prune(db *sql.DB, before int64) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("DELETE FROM samples WHERE ts < ?", before); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM latest WHERE ts < ?", before); err != nil {
		return err
	}
	return tx.Commit()
}

func collect(db *sql.DB, now time.Time, previous map[string]counters, disk bool) (map[string]counters, error) {
	next := map[string]counters{}
	points := []sample{}
	err := filepath.WalkDir(cgroupDir, func(dir string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
				return nil
			}
			return err
		}
		if !entry.IsDir() {
			return nil
		}
		var id string
		if match := dockerGroup.FindStringSubmatch(entry.Name()); match != nil {
			id = match[1]
		} else if filepath.Base(filepath.Dir(dir)) == "docker" && containerID.MatchString(entry.Name()) {
			id = entry.Name()
		} else {
			return nil
		}
		point, counter, ok := measure(dir, id, now, previous[id], disk)
		if ok {
			points = append(points, point)
			next[id] = counter
		}
		return filepath.SkipDir
	})
	if err != nil || len(points) == 0 {
		return next, err
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, point := range points {
		if _, err := tx.Exec("INSERT INTO samples VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			point.ID, point.Time, point.Started, point.CPU, point.Memory, point.MemoryLimit,
			point.DiskRead, point.DiskWrite, point.Throttled, point.OOMKills); err != nil {
			return nil, err
		}
		if _, err := tx.Exec("INSERT INTO latest VALUES (?, ?) ON CONFLICT(id) DO UPDATE SET ts=excluded.ts", point.ID, point.Time); err != nil {
			return nil, err
		}
	}
	return next, tx.Commit()
}

func measure(dir, id string, now time.Time, previous counters, disk bool) (sample, counters, bool) {
	cpu := readFields(filepath.Join(dir, "cpu.stat"))
	memory := readNumber(filepath.Join(dir, "memory.current"))
	usage, ok := cpu["usage_usec"]
	inode := groupIdentity(dir)
	if !ok || memory < 0 || inode == "" {
		return sample{}, counters{}, false
	}
	point := sample{
		ID: id, Name: id[:12], Time: now.UnixMilli(), Started: inode,
		CPU: -1, Memory: memory, MemoryLimit: readNumber(filepath.Join(dir, "memory.max")),
		DiskRead: -1, DiskWrite: -1, NetRX: -1, NetTX: -1,
		Throttled: cpu["nr_throttled"], OOMKills: readFields(filepath.Join(dir, "memory.events"))["oom_kill"],
	}
	if previous.inode == inode && usage >= previous.usage && now.After(previous.at) {
		point.CPU = float64(usage-previous.usage) / now.Sub(previous.at).Seconds() / 10_000
	}
	if disk {
		point.DiskRead, point.DiskWrite = readDisk(filepath.Join(dir, "io.stat"))
	}
	return point, counters{now, usage, inode}, true
}

func readNumber(path string) int64 {
	raw, err := os.ReadFile(path)
	value, parseErr := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || parseErr != nil {
		return -1
	}
	return value
}

func readFields(path string) map[string]int64 {
	raw, _ := os.ReadFile(path)
	values := make(map[string]int64)
	for line := range strings.SplitSeq(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 {
			if value, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
				values[fields[0]] = value
			}
		}
	}
	return values
}

func readDisk(path string) (int64, int64) {
	file, err := os.Open(path)
	if err != nil {
		return -1, -1
	}
	defer file.Close()
	var read, write int64
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		for _, item := range strings.Fields(scanner.Text()) {
			key, value, _ := strings.Cut(item, "=")
			number, _ := strconv.ParseInt(value, 10, 64)
			switch key {
			case "rbytes":
				read += number
			case "wbytes":
				write += number
			}
		}
	}
	if scanner.Err() != nil {
		return -1, -1
	}
	return read, write
}

const pointColumns = "s.id,s.ts,s.generation,s.cpu,s.memory,s.memory_limit,s.disk_read,s.disk_write,s.throttled,s.oom_kills"

func query(db *sql.DB, args []string) error {
	cfg := readConfig()
	encoder := json.NewEncoder(os.Stdout)
	switch args[0] {
	case "latest":
		points, err := readPoints(db, "SELECT "+pointColumns+" FROM latest l JOIN samples s ON (s.id, s.ts) = (l.id, l.ts) WHERE l.ts >= ? ORDER BY l.ts DESC LIMIT 2000",
			time.Now().Add(-time.Duration(cfg.Days)*24*time.Hour).UnixMilli())
		if err != nil {
			return err
		}
		return encoder.Encode(struct {
			config
			Latest []sample `json:"latest"`
		}{cfg, points})
	case "history":
		if len(args) != 3 || !containerID.MatchString(args[1]) {
			return errors.New("expected container ID and duration")
		}
		minutes, err := strconv.Atoi(args[2])
		if err != nil || minutes < 1 || minutes > 365*1440 {
			return errors.New("invalid history duration")
		}
		now := time.Now()
		window := min(minutes, cfg.Days*1440)
		start := now.Add(-time.Duration(window) * time.Minute).UnixMilli()
		bucket := max(int64(cfg.Interval)*1000, int64(window)*60_000/800)
		points, err := readPoints(db, "SELECT "+pointColumns+` FROM samples s WHERE id = ? AND ts IN (
			SELECT max(ts) FROM samples WHERE id = ? AND ts >= ? GROUP BY (ts - ?) / ?
		) ORDER BY ts`, args[1], args[1], start, start, bucket)
		if err != nil {
			return err
		}
		return encoder.Encode(points)
	default:
		return errors.New("unknown collector command")
	}
}

func readPoints(db *sql.DB, query string, args ...any) ([]sample, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	points := []sample{}
	for rows.Next() {
		point := sample{NetRX: -1, NetTX: -1}
		if err := rows.Scan(&point.ID, &point.Time, &point.Started, &point.CPU, &point.Memory, &point.MemoryLimit,
			&point.DiskRead, &point.DiskWrite, &point.Throttled, &point.OOMKills); err != nil {
			return nil, err
		}
		point.Name = point.ID[:12]
		points = append(points, point)
	}
	return points, rows.Err()
}
