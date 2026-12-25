package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-faster/errors"
)

// ffprobeOutput is the part of `ffprobe -of json` output probeVideo asks for.
type ffprobeOutput struct {
	Streams []struct {
		Width    int    `json:"width"`
		Height   int    `json:"height"`
		Duration string `json:"duration"`
		Tags     struct {
			Rotate string `json:"rotate"`
		} `json:"tags"`
		SideData []struct {
			Rotation *float64 `json:"rotation"`
		} `json:"side_data_list"`
	} `json:"streams"`
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
}

// parseFFprobe reads the first video stream's duration and displayed size. A
// stream rotated by 90 or 270 degrees is shown with width and height swapped.
func parseFFprobe(data []byte) (videoMeta, error) {
	var out ffprobeOutput
	if err := json.Unmarshal(data, &out); err != nil {
		return videoMeta{}, errors.Wrap(err, "parse ffprobe output")
	}
	if len(out.Streams) == 0 {
		return videoMeta{}, errors.New("ffprobe found no video stream")
	}
	s := out.Streams[0]
	meta := videoMeta{Width: s.Width, Height: s.Height}

	duration := s.Duration
	if d, err := strconv.ParseFloat(duration, 64); err != nil || d <= 0 {
		duration = out.Format.Duration
	}
	if d, err := strconv.ParseFloat(duration, 64); err == nil && d > 0 {
		meta.Duration = d
	}

	rotation := 0.0
	if r, err := strconv.ParseFloat(s.Tags.Rotate, 64); err == nil {
		rotation = r
	}
	for _, sd := range s.SideData {
		if sd.Rotation != nil {
			rotation = *sd.Rotation
		}
	}
	if q := int(rotation) % 180; q == 90 || q == -90 {
		meta.Width, meta.Height = meta.Height, meta.Width
	}
	return meta, nil
}

// probeVideo reads a video's duration and size with ffprobe.
func probeVideo(ctx context.Context, path string) (videoMeta, error) {
	abs, err := filepath.Abs(path) // never let a name starting with "-" read as an option
	if err != nil {
		return videoMeta{}, errors.Wrap(err, "resolve path")
	}
	var stderr bytes.Buffer
	// #nosec G204 // fixed program and options; the path is the file the user names
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=width,height,duration:stream_tags=rotate:stream_side_data=rotation:format=duration",
		"-of", "json", abs)
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if errors.Is(err, exec.ErrNotFound) {
		return videoMeta{}, usageError{errors.New("ffprobe (from ffmpeg) is not installed: install it, " +
			"or pass --duration, --width and --height")}
	}
	if err != nil {
		return videoMeta{}, errors.Wrapf(err, "ffprobe: %s", strings.TrimSpace(stderr.String()))
	}
	meta, err := parseFFprobe(data)
	if err != nil {
		return videoMeta{}, err
	}
	return meta, nil
}
