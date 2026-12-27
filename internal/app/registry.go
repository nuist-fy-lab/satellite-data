package app

import (
	"fmt"
	"net/http"

	"github.com/nuist-fy-lab/satellite-data/internal/objectstore"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/calipso"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/cloudsat"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/earthcare"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/eumetsat"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/goes"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/gpm"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/himawari"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/laads"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/sentinel"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/viirs"
)

func NewRegistry() (*provider.Registry, error) {
	return NewRegistryWithClients(nil, nil)
}

// NewRegistryWithClients wires the site-specific clients. A nil EarthCARE
// client uses the process default.
func NewRegistryWithClients(reader cloudsat.MetadataReader, earthcareClient *http.Client) (*provider.Registry, error) {
	objects := objectstore.NewClient(nil)
	providers := make([]provider.Provider, 0, 18)
	for _, satellite := range []int{16, 17, 18, 19} {
		p, err := goes.New(satellite, objects)
		if err != nil {
			return nil, fmt.Errorf("create GOES-%d provider: %w", satellite, err)
		}
		providers = append(providers, p)
	}
	for _, satellite := range []int{8, 9} {
		p, err := himawari.New(satellite, objects)
		if err != nil {
			return nil, fmt.Errorf("create Himawari-%d provider: %w", satellite, err)
		}
		providers = append(providers, p)
	}
	providers = append(providers, eumetsat.New(nil))
	providers = append(providers, eumetsat.NewIASI(nil))
	providers = append(providers, eumetsat.NewIASING(nil))
	providers = append(providers, laads.New(nil))
	providers = append(providers, viirs.New(nil))
	providers = append(providers, earthcare.New(earthcareClient))
	providers = append(providers, calipso.New(nil))
	providers = append(providers, gpm.New(nil))
	providers = append(providers, sentinel.New(nil))
	providers = append(providers, cloudsat.NewWithMetadata(nil, reader))
	providers = append(providers, copernicus.New(copernicus.ERA5, nil), copernicus.New(copernicus.CAMS, nil))
	return provider.NewRegistry(providers...), nil
}
