package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/central"
	"github.com/nuist-fy-lab/satellite-data/internal/downloader"
	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

func (s *Server) era5Activity(w http.ResponseWriter, r *http.Request) {
	s.serveReanalysisActivity(w, r, false)
}

func (s *Server) era5CDSLimits(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodPut {
		if !s.authorizeAdminMutation(w, r) {
			return
		}
	} else if _, err := s.adminUser(r); err != nil {
		s.writeAdminError(w, r)
		return
	}
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("ERA5 调度设置暂不可用"))
		return
	}
	var limits state.ERA5CDSLimits
	var err error
	if r.Method == http.MethodPut {
		var input struct {
			Queue int `json:"queue_limit"`
		}
		if err := decodeRequestJSON(w, r, &input); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		limits, err = s.store.SetERA5CDSQueueLimit(r.Context(), input.Queue)
	} else {
		limits, err = s.store.ERA5CDSLimits(r.Context())
	}
	if errors.Is(err, state.ErrERA5QueueLimit) {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("ERA5 调度设置暂不可用"))
		return
	}
	writeJSON(w, http.StatusOK, limits)
}

func (s *Server) reanalysisActivity(w http.ResponseWriter, r *http.Request) {
	s.serveReanalysisActivity(w, r, true)
}

func (s *Server) serveReanalysisActivity(w http.ResponseWriter, r *http.Request, allSources bool) {
	w.Header().Set("Cache-Control", "no-store")
	user, ok := s.orderUser(w, r)
	if !ok {
		return
	}
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("无法读取再分析任务"))
		return
	}
	owner := user.ID
	if user.Role == "admin" {
		owner = ""
	}
	var items []state.ERA5OrderActivity
	var err error
	var pages int
	page := 1
	if allSources {
		if raw := r.URL.Query().Get("page"); raw != "" {
			page, err = strconv.Atoi(raw)
			if err != nil || page < 1 || page > 1000000 {
				writeError(w, http.StatusBadRequest, errors.New("无效的任务页码"))
				return
			}
		}
		items, pages, err = s.store.ReanalysisOrderPage(r.Context(), owner, page)
	} else {
		items, err = s.store.RecentERA5Orders(r.Context(), owner)
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("无法读取再分析任务"))
		return
	}
	gee := make([]era5daily.GEEActivity, 0)
	if s.central != nil && s.central.DailyArchive != nil {
		for _, batch := range s.central.DailyArchive.GEEActivity() {
			visible := slices.ContainsFunc(items, func(order state.ERA5OrderActivity) bool { return order.ID == batch.OrderID })
			if allSources && !visible {
				if owner == "" {
					visible = true
				} else {
					_, err := s.store.DownloadRequestOwned(r.Context(), batch.OrderID, owner)
					visible = err == nil
				}
			}
			if visible {
				gee = append(gee, batch)
			}
		}
	}
	var cds *downloader.ProviderStatus
	var ads *downloader.ProviderStatus
	if s.downloader != nil {
		statuses, err := s.downloader.Providers(r.Context())
		if err == nil {
			index := slices.IndexFunc(statuses, func(status downloader.ProviderStatus) bool { return status.SourceID == copernicus.ERA5 })
			if index >= 0 {
				statuses[index].AuthRef = ""
				cds = &statuses[index]
			}
			if allSources {
				index = slices.IndexFunc(statuses, func(status downloader.ProviderStatus) bool { return status.SourceID == copernicus.CAMS })
				if index >= 0 {
					statuses[index].AuthRef = ""
					ads = &statuses[index]
				}
			}
		}
	}
	pipeline, err := s.store.ERA5PipelineStatus(r.Context(), owner)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("无法读取 ERA5 批次进度"))
		return
	}
	payload := map[string]any{"orders": items, "gee": gee, "cds": cds, "pipeline": pipeline}
	if allSources {
		payload["page"], payload["pages"] = page, pages
		payload["ads"] = ads
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) era5DailyInventory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	query := r.URL.Query()
	name, group, day := query.Get("variable"), query.Get("group"), query.Get("day")
	summary := query.Get("view") == "summary"
	if name == "" && group == "" && !summary && day == "" {
		writeJSON(w, http.StatusOK, map[string]any{"variables": era5daily.Variables, "levels": era5daily.PressureLevels})
		return
	}
	if group != "" && (name != "" || (group != "all" && group != "single" && group != "pressure")) {
		writeError(w, http.StatusBadRequest, errors.New("归档分组无效"))
		return
	}
	var year, month int
	if yearArg := query.Get("year"); yearArg != "" {
		year, _ = strconv.Atoi(yearArg)
		if year < 1940 || year > time.Now().UTC().Year() {
			writeError(w, http.StatusBadRequest, errors.New("请选择有效的年份"))
			return
		}
		if monthArg := query.Get("month"); monthArg != "" {
			month, _ = strconv.Atoi(monthArg)
			if month < 1 || month > 12 {
				writeError(w, http.StatusBadRequest, errors.New("请选择有效的月份"))
				return
			}
		}
	}
	variables := make([]era5daily.Variable, 0, len(era5daily.Variables))
	if name != "" {
		index := slices.IndexFunc(era5daily.Variables, func(v era5daily.Variable) bool { return v.ID == name })
		if index < 0 {
			writeError(w, http.StatusBadRequest, errors.New("归档变量无效"))
			return
		}
		variables = append(variables, era5daily.Variables[index])
	} else {
		for _, variable := range era5daily.Variables {
			if group == "" || group == "all" || variable.Pressure == (group == "pressure") {
				variables = append(variables, variable)
			}
		}
	}
	if day != "" {
		parsed, err := time.Parse(time.DateOnly, day)
		if err != nil || parsed.Format(time.DateOnly) != day || name == "" || year != 0 || summary {
			writeError(w, http.StatusBadRequest, errors.New("请选择有效的归档日期和变量"))
			return
		}
	}
	if s.central == nil || s.central.DailyArchive == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("ERA5 逐日归档不可用"))
		return
	}
	calendar := s.central.DailyArchive.Calendar()
	if calendar == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("ERA5 归档索引正在准备，请稍后刷新"))
		return
	}
	switch {
	case day != "":
		writeJSON(w, http.StatusOK, calendar.Day(variables[0], day))
	case summary || group != "":
		summary := calendar.Summary(variables, year, month)
		activity := s.era5CalendarActivity(r, variables, summary.Year, month)
		writeJSON(w, http.StatusOK, struct {
			era5daily.CalendarSummary
			Activity  map[string][]calendarActivity `json:"activity,omitempty"`
			Variables []era5daily.Variable          `json:"variables"`
			Levels    []int                         `json:"levels"`
		}{summary, activity, era5daily.Variables, era5daily.PressureLevels})
	case year == 0:
		writeJSON(w, http.StatusOK, map[string]any{"years": calendar.Years(variables)})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"days": calendar.Days(variables[0], year, month)})
	}
}

func (s *Server) era5Inventory(w http.ResponseWriter, r *http.Request) {
	s.serveReanalysisInventory(w, r, copernicus.ERA5)
}

func (s *Server) reanalysisInventory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.inventory.write(w, r) {
		return
	}
	if query := r.URL.Query(); query.Get("view") == "summary" || query.Get("unclassified") != "" {
		writeError(w, http.StatusServiceUnavailable, errors.New("库存正在准备，请稍后刷新"))
		return
	}
	s.serveReanalysisInventory(w, r, "")
}

func (s *Server) serveReanalysisInventory(w http.ResponseWriter, r *http.Request, source string) {
	w.Header().Set("Cache-Control", "no-store")
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("archive store unavailable"))
		return
	}
	inventory, err := s.store.OnDemandInventory(r.Context(), source)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, inventory)
}

func (s *Server) reanalysisProvider(w http.ResponseWriter, source string) *copernicus.Provider {
	if s.registry != nil {
		p, err := s.registry.Provider(source)
		if err == nil {
			if dataStore, ok := provider.Underlying(p).(*copernicus.Provider); ok {
				return dataStore
			}
		}
	}
	writeError(w, http.StatusServiceUnavailable, errors.New("reanalysis provider unavailable"))
	return nil
}

func (s *Server) era5Schema(w http.ResponseWriter, r *http.Request) {
	s.serveReanalysisSchema(w, r, copernicus.ERA5, r.URL.Query().Get("collection"))
}

func (s *Server) reanalysisSchema(w http.ResponseWriter, r *http.Request) {
	collection := r.URL.Query().Get("collection")
	source, err := copernicus.CollectionSource(collection)
	if err != nil {
		writeReanalysisError(w, err)
		return
	}
	s.serveReanalysisSchema(w, r, source, collection)
}

func (s *Server) serveReanalysisSchema(w http.ResponseWriter, r *http.Request, source, collection string) {
	p := s.reanalysisProvider(w, source)
	if p == nil {
		return
	}
	process, err := p.Process(r.Context(), collection)
	if err != nil {
		writeReanalysisError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, process)
}

func (s *Server) era5Submit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.authorizeERA5(w, r, true) {
		return
	}
	var submission copernicus.Submission
	if err := decodeRequestJSON(w, r, &submission); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	source, err := copernicus.CollectionSource(submission.CollectionID)
	if err != nil || source != copernicus.ERA5 {
		writeReanalysisError(w, provider.ErrUnsupportedCollection)
		return
	}
	if s.reanalysisProvider(w, copernicus.ERA5) == nil {
		return
	}
	if s.central == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("central access store unavailable"))
		return
	}
	job, err := s.central.Submit(r.Context(), submission)
	if err != nil {
		writeReanalysisError(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/era5/requests/"+job.ID)
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) era5Job(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.authorizeERA5(w, r, false) {
		return
	}
	if s.reanalysisProvider(w, copernicus.ERA5) == nil {
		return
	}
	if s.central == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("central access store unavailable"))
		return
	}
	job, err := s.central.Job(r.Context(), copernicus.ERA5, r.PathValue("id"))
	if err != nil {
		writeReanalysisError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) era5Result(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.authorizeERA5(w, r, false) {
		return
	}
	if s.reanalysisProvider(w, copernicus.ERA5) == nil {
		return
	}
	if s.central == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("central access store unavailable"))
		return
	}
	asset, err := s.central.Result(r.Context(), copernicus.ERA5, r.PathValue("id"))
	if err != nil {
		writeReanalysisError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, asset)
}

func (s *Server) authorizeERA5(w http.ResponseWriter, r *http.Request, mutation bool) bool {
	if r.Header.Get("Authorization") != "" {
		user, err := s.cliUser(r)
		if err != nil || user.Role != "admin" {
			writeError(w, http.StatusForbidden, errors.New("administrator role required"))
			return false
		}
		if mutation && !sameOrigin(w, r) {
			return false
		}
		return true
	}
	if mutation {
		return s.authorizeAdminMutation(w, r)
	}
	if _, err := s.adminUser(r); err != nil {
		s.writeAdminError(w, r)
		return false
	}
	return true
}

func writeReanalysisError(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	var response *copernicus.HTTPError
	switch {
	case errors.Is(err, central.ErrNoRoute):
		status = http.StatusServiceUnavailable
	case errors.Is(err, central.ErrChangedCredential):
		status = http.StatusConflict
	case errors.Is(err, sql.ErrNoRows):
		status = http.StatusNotFound
		err = errors.New("CDS centre job route not found")
	case errors.Is(err, copernicus.ErrCredentialsRequired):
		status = http.StatusServiceUnavailable
	case errors.Is(err, provider.ErrUnsupportedCollection):
		status = http.StatusBadRequest
	case errors.Is(err, copernicus.ErrInvalidRequest):
		status = http.StatusBadRequest
	case errors.As(err, &response):
		if response.Status == http.StatusBadRequest || response.Status == http.StatusUnprocessableEntity {
			status = http.StatusBadRequest
		}
		if response.Status == http.StatusNotFound {
			status = http.StatusNotFound
		}
		if response.Status == http.StatusConflict {
			status = http.StatusConflict
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeError(w, status, err)
}

type calendarActivity struct {
	Variable string   `json:"variable"`
	Levels   []string `json:"levels,omitempty"`
	Status   string   `json:"status"`
}

// Live progress is optional. A slow scheduler must not block the persisted calendar.
func (s *Server) era5CalendarActivity(r *http.Request, variables []era5daily.Variable, year, month int) map[string][]calendarActivity {
	if s.store == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 500*time.Millisecond)
	defer cancel()
	owner := ""
	if s.portalAuth {
		user, err := s.webUser(r.WithContext(ctx))
		if err != nil || user.ID == "" {
			return nil
		}
		if user.Role != "admin" {
			owner = user.ID
		}
	}
	start := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(1, 0, 0)
	if month > 0 {
		start = start.AddDate(0, month-1, 0)
		end = start.AddDate(0, 1, 0)
	}
	work, err := s.store.ERA5CalendarActivity(ctx, owner, start, end)
	if err != nil {
		return nil
	}
	gee := s.central.DailyArchive.GEEActivity()
	result := make(map[string][]calendarActivity)
	for _, item := range work {
		stage := item.Stage
		if stage == "gee_pending" {
			i := slices.IndexFunc(gee, func(g era5daily.GEEActivity) bool { return g.BatchID == item.ID })
			if i < 0 {
				continue
			}
			stage = gee[i].Stage
		}
		status := "processing"
		if stage == "downloading" {
			status = "downloading"
		}
		for _, v := range variables {
			if !slices.Contains(item.Variables, v.ID) {
				continue
			}
			for date := item.Start; date.Before(item.End); date = date.AddDate(0, 0, 1) {
				key := date.Format(time.DateOnly)
				result[key] = append(result[key], calendarActivity{v.ID, item.Levels, status})
			}
		}
	}
	return result
}
