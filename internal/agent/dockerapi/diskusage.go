package dockerapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Plan 0019 D8: one GET /system/df, decoded as a stream into small aggregates. Facts
// only: no policy, and no name, label value or path of a foreign object is kept (an
// image's id is, and counts). Plan 0022 reuses it.

const (
	// DiskUsageTimeout bounds the /system/df call: Docker measures every volume, which
	// can take a while on large ones.
	DiskUsageTimeout = 60 * time.Second
	// maxDiskUsageBody caps what is read of the answer.
	maxDiskUsageBody = 16 << 20
	// maxDiskUsageElems caps the elements read of each array (images are further capped
	// at maxImages in the result).
	maxDiskUsageElems = 200000
)

// DFImage is one image as /system/df lists it.
type DFImage struct {
	ID         string `json:"id"`
	Size       int64  `json:"size"`
	SharedSize int64  `json:"shared_size" doc:"bytes of layers shared with other images; -1 when Docker does not say"`
	Containers int64  `json:"containers" doc:"how many containers use the image; -1 when Docker does not say"`
}

// ContainerAgg sums containers by whether they are this install's.
type ContainerAgg struct {
	Count         int   `json:"count"`
	SizeRw        int64 `json:"size_rw" doc:"bytes of the containers' own writable layers (those that reported a size)"`
	Unknown       int   `json:"unknown" doc:"containers that reported no size"`
	Stopped       int   `json:"stopped"`
	StoppedSizeRw int64 `json:"stopped_size_rw"`
}

// VolumeAgg sums volumes of one group.
type VolumeAgg struct {
	Count   int   `json:"count"`
	Size    int64 `json:"size" doc:"bytes of the volumes that reported a size"`
	Unknown int   `json:"unknown" doc:"volumes that reported no size (Docker's -1: not a local volume, or not measured)"`
	Unused  int64 `json:"unused" doc:"bytes of the measured volumes no container uses"`
}

// BuildCacheAgg is Docker's own build cache.
type BuildCacheAgg struct {
	Entries     int   `json:"entries"`
	Total       int64 `json:"total"`
	Reclaimable int64 `json:"reclaimable" doc:"entries not in use and not shared"`
}

// DiskUsage is /system/df reduced to what ServerDock shows.
type DiskUsage struct {
	LayersSize      int64     `json:"layers_size" doc:"bytes of all image layers, shared layers counted once; -1 when Docker does not say"`
	Images          []DFImage `json:"images"`
	ImagesTruncated bool      `json:"images_truncated,omitempty" doc:"more images than the list holds (2,000)"`
	// Containers: this install's own, and the rest.
	OurContainers   ContainerAgg `json:"our_containers"`
	OtherContainers ContainerAgg `json:"other_containers"`
	// Volumes in three groups: the BuildKit cache volume (by its exact name AND label), this
	// install's other volumes, and the rest.
	BuildCacheVolume VolumeAgg     `json:"build_cache_volume"`
	OurVolumes       VolumeAgg     `json:"our_volumes"`
	OtherVolumes     VolumeAgg     `json:"other_volumes"`
	BuildCache       BuildCacheAgg `json:"build_cache"`
}

// DiskUsage reads /system/df. instance is this install's id (the serverdock.instance
// label of its containers and volumes), cacheVolume the exact name of its BuildKit cache
// volume, and cacheLabel the label key that volume must carry with value instance.
func (c *Client) DiskUsage(ctx context.Context, instance, cacheVolume, cacheLabel string) (DiskUsage, error) {
	if instance == "" || cacheVolume == "" || cacheLabel == "" {
		return DiskUsage{}, errors.New("dockerapi: disk usage needs the install's labels")
	}
	cctx, cancel := context.WithTimeout(ctx, DiskUsageTimeout)
	defer cancel()
	resp, err := c.streamWith(cctx, http.MethodGet, "/system/df", nil, nil, nil)
	if err != nil {
		return DiskUsage{}, err
	}
	defer resp.Body.Close()
	return decodeDiskUsage(io.LimitReader(resp.Body, maxDiskUsageBody), instance, cacheVolume, cacheLabel)
}

// decodeDiskUsage streams the answer: the four arrays are read one element at a time into
// small structs, so the whole body is never held.
func decodeDiskUsage(r io.Reader, instance, cacheVolume, cacheLabel string) (DiskUsage, error) {
	out := DiskUsage{LayersSize: -1, Images: []DFImage{}}
	dec := json.NewDecoder(r)
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return DiskUsage{}, errors.New("dockerapi: disk usage: not an object")
	}
	bad := func(err error) (DiskUsage, error) {
		return DiskUsage{}, fmt.Errorf("dockerapi: disk usage: %w", err)
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return bad(err)
		}
		key, _ := kt.(string)
		switch key {
		case "LayersSize":
			var n int64
			if err := dec.Decode(&n); err != nil {
				return bad(err)
			}
			out.LayersSize = max(n, -1)
		case "Images":
			err = streamArray(dec, func() error {
				var e struct {
					ID         string `json:"Id"`
					Size       int64
					SharedSize int64
					Containers int64
				}
				if err := dec.Decode(&e); err != nil {
					return err
				}
				if !isImageID(e.ID) {
					return nil
				}
				if len(out.Images) >= maxImages {
					out.ImagesTruncated = true
					return nil
				}
				out.Images = append(out.Images, DFImage{ID: e.ID, Size: max(e.Size, 0), SharedSize: max(e.SharedSize, -1), Containers: max(e.Containers, -1)})
				return nil
			})
		case "Containers":
			err = streamArray(dec, func() error {
				var e struct {
					SizeRw *int64
					State  string
					Labels map[string]string
				}
				if err := dec.Decode(&e); err != nil {
					return err
				}
				agg := &out.OtherContainers
				if e.Labels["serverdock.instance"] == instance {
					agg = &out.OurContainers
				}
				agg.Count++
				stopped := e.State != "running" && e.State != "restarting" && e.State != "paused"
				if stopped {
					agg.Stopped++
				}
				if e.SizeRw == nil || *e.SizeRw < 0 {
					agg.Unknown++
					return nil
				}
				agg.SizeRw += *e.SizeRw
				if stopped {
					agg.StoppedSizeRw += *e.SizeRw
				}
				return nil
			})
		case "Volumes":
			err = streamArray(dec, func() error {
				var e struct {
					Name      string
					Labels    map[string]string
					UsageData *struct{ Size, RefCount int64 }
				}
				if err := dec.Decode(&e); err != nil {
					return err
				}
				agg := &out.OtherVolumes
				switch {
				// The caches of previews are named after production's.
				case (e.Name == cacheVolume || strings.HasPrefix(e.Name, cacheVolume+"-")) && e.Labels[cacheLabel] == instance:
					agg = &out.BuildCacheVolume
				case e.Labels["serverdock.instance"] == instance:
					agg = &out.OurVolumes
				}
				agg.Count++
				if e.UsageData == nil || e.UsageData.Size < 0 {
					agg.Unknown++
					return nil
				}
				agg.Size += e.UsageData.Size
				if e.UsageData.RefCount == 0 {
					agg.Unused += e.UsageData.Size
				}
				return nil
			})
		case "BuildCache":
			err = streamArray(dec, func() error {
				var e struct {
					InUse, Shared bool
					Size          int64
				}
				if err := dec.Decode(&e); err != nil {
					return err
				}
				out.BuildCache.Entries++
				out.BuildCache.Total += max(e.Size, 0)
				if !e.InUse && !e.Shared {
					out.BuildCache.Reclaimable += max(e.Size, 0)
				}
				return nil
			})
		default:
			var skip json.RawMessage
			err = dec.Decode(&skip)
		}
		if err != nil {
			return bad(err)
		}
	}
	if _, err := dec.Token(); err != nil {
		return bad(err)
	}
	return out, nil
}

// streamArray calls one for each element of the array the decoder is at (null is an
// empty array, as Docker sends it). one must decode exactly one element.
func streamArray(dec *json.Decoder, one func() error) error {
	t, err := dec.Token()
	if err != nil {
		return err
	}
	if t == nil {
		return nil
	}
	if t != json.Delim('[') {
		return errors.New("not an array")
	}
	for n := 0; dec.More(); n++ {
		if n >= maxDiskUsageElems {
			return errors.New("too many entries")
		}
		if err := one(); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}
