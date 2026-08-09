package main

// The Moment's own API for the print gateway: the per-printer key a slicer
// needs, and the actions on a job that was held back.
//
// A held job is the case the user asked for by name — the spool is wrong,
// missing or short, and rather than making them re-slice, The Moment offers to
// fix the assignment and send the job on. Cancelling drops it.

import (
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// SetGateway attaches the running gateway, or nil when it is switched off.
func (ws *WebServer) SetGateway(gateway *GatewayServer) {
	ws.gateway = gateway
}

func (ws *WebServer) registerGatewayRoutes(api *gin.RouterGroup) {
	api.GET("/gateway/status", ws.gatewayStatusHandler)
	api.GET("/gateway/activity", ws.gatewayActivityHandler)
	api.GET("/gateway/stats", ws.gatewayStatsHandler)
	api.GET("/gateway/held", ws.gatewayHeldListHandler)
	api.POST("/gateway/held/:job_id/release", ws.gatewayHeldReleaseHandler)
	api.DELETE("/gateway/held/:job_id", ws.gatewayHeldCancelHandler)
	api.GET("/printers/:id/gateway-key", ws.gatewayKeyHandler)
	api.POST("/printers/:id/gateway-key/regenerate", ws.gatewayKeyRegenerateHandler)
}

// gatewayStatusHandler reports whether the gateway is running, so the UI can
// show it as off rather than as an error.
func (ws *WebServer) gatewayStatusHandler(c *gin.Context) {
	if ws.gateway == nil {
		c.JSON(http.StatusOK, gin.H{"enabled": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"enabled": true,
		"port":    ws.gateway.port,
	})
}

// heldJobView is a held job as the UI needs it. The G-code content is
// deliberately absent: it can be tens of megabytes, and nothing on screen wants
// it.
type heldJobView struct {
	ID        string   `json:"id"`
	PrinterID string   `json:"printer_id"`
	Filename  string   `json:"filename"`
	Material  string   `json:"material"`
	Grams     float64  `json:"grams"`
	Problems  []string `json:"problems"`
	HeldAt    string   `json:"held_at"`
	ExpiresAt string   `json:"expires_at"`
}

func (ws *WebServer) gatewayHeldListHandler(c *gin.Context) {
	if ws.gateway == nil {
		c.JSON(http.StatusOK, []heldJobView{})
		return
	}

	entries := ws.gateway.held.list()
	out := make([]heldJobView, 0, len(entries))
	for _, entry := range entries {
		var grams float64
		for _, usage := range entry.Job.RequiredByTool {
			grams += usage.Grams
		}
		out = append(out, heldJobView{
			ID:        entry.ID,
			PrinterID: entry.PrinterID,
			Filename:  entry.Job.Filename,
			Material:  entry.Job.Material,
			Grams:     grams,
			Problems:  problemMessages(entry.Problems),
			HeldAt:    entry.HeldAt.Format("2006-01-02T15:04:05Z07:00"),
			ExpiresAt: entry.ExpiresAt.Format("2006-01-02T15:04:05Z07:00"),
		})
	}
	c.JSON(http.StatusOK, out)
}

// gatewayHeldReleaseHandler sends a held job to its printer.
//
// The job is re-evaluated first rather than sent on trust. The user held it
// because something was wrong, and between then and now they have been changing
// spool assignments — releasing blindly would happily print onto the same empty
// spool that caused the hold, which is worse than never having held it.
func (ws *WebServer) gatewayHeldReleaseHandler(c *gin.Context) {
	if ws.gateway == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "the print gateway is not enabled"})
		return
	}

	// take() removes the job unconditionally, so a double-click cannot send two
	// copies to the printer.
	entry := ws.gateway.held.take(c.Param("job_id"))
	if entry == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "that job is no longer held — it may have expired"})
		return
	}

	printers, err := ws.bridge.GetAllPrinterConfigs()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load printers: " + err.Error()})
		return
	}
	config, ok := printers[entry.PrinterID]
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "the target printer no longer exists"})
		return
	}

	problems, checks, err := ws.bridge.EvaluateJob(entry.PrinterID, config, entry.Job)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "could not re-check filament: " + err.Error()})
		return
	}

	// A release is a gateway decision like any other, and it is re-checked
	// rather than sent on trust — so it belongs in the record with the rest.
	ev := &GatewayEvent{
		PrinterID:   entry.PrinterID,
		PrinterName: config.Name,
		Filename:    entry.Job.Filename,
		Material:    entry.Job.Material,
		SizeBytes:   len(entry.Job.Content),
		Checked:     SummariseChecks(checks),
	}
	for _, usage := range entry.Job.RequiredByTool {
		ev.GramsRequired += usage.Grams
	}
	if err := ws.bridge.BeginGatewayEvent(ev); err != nil {
		log.Printf("🚪 [Gateway] could not record the released job: %v", err)
	}
	finish := func(status, detail string) {
		ev.Status = status
		ev.Detail = detail
		if err := ws.bridge.FinishGatewayEvent(ev); err != nil {
			log.Printf("🚪 [Gateway] could not record the release outcome: %v", err)
		}
	}

	if len(problems) > 0 {
		// Put it back so the user can fix the spool and try again, rather than
		// losing the job to a failed release.
		ws.gateway.held.put(entry.ID, entry.PrinterID, entry.Job, problems)
		finish(GatewayStatusHeld, strings.Join(problemMessages(problems), "; "))
		c.JSON(http.StatusConflict, gin.H{
			"error":    "still not ready to print",
			"problems": problemMessages(problems),
		})
		return
	}

	uploader, err := ws.bridge.UploaderFor(entry.PrinterID, config)
	if err != nil {
		ws.gateway.held.put(entry.ID, entry.PrinterID, entry.Job, entry.Problems)
		finish(GatewayStatusHeld, err.Error())
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	if err := uploader.UploadGcode(entry.Job.Filename, entry.Job.Content, entry.Job.StartPrint); err != nil {
		ws.gateway.held.put(entry.ID, entry.PrinterID, entry.Job, entry.Problems)
		finish(GatewayStatusHeld, "the printer refused the file: "+err.Error())
		c.JSON(http.StatusBadGateway, gin.H{"error": "the printer refused the file: " + err.Error()})
		return
	}

	log.Printf("🚪 [Gateway] released %s to %s — %s",
		entry.Job.Filename, config.Name, ev.Checked)
	finish(GatewayStatusSent, "released after a spool fix")

	c.JSON(http.StatusOK, gin.H{
		"status":   "sent",
		"printer":  config.Name,
		"filename": entry.Job.Filename,
		"started":  entry.Job.StartPrint,
	})
}

// gatewayActivityHandler lists recent gateway decisions, newest first.
func (ws *WebServer) gatewayActivityHandler(c *gin.Context) {
	limit := 25
	if v := c.Query("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	events, err := ws.bridge.RecentGatewayEvents(limit)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if events == nil {
		events = []GatewayEvent{}
	}
	c.JSON(http.StatusOK, events)
}

// gatewayStatsHandler returns the running tally — how much went through, and
// how much was stopped before it wasted anything.
func (ws *WebServer) gatewayStatsHandler(c *gin.Context) {
	stats, err := ws.bridge.GatewayEventStats()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, stats)
}

// gatewayHeldCancelHandler drops a held job.
func (ws *WebServer) gatewayHeldCancelHandler(c *gin.Context) {
	if ws.gateway == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "the print gateway is not enabled"})
		return
	}
	if entry := ws.gateway.held.take(c.Param("job_id")); entry == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "that job is no longer held"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "cancelled"})
}

// gatewayKeyHandler returns the API key to paste into a slicer for this
// printer. It is what routes a job to the right machine, so it is shown
// per-printer rather than as one global setting.
func (ws *WebServer) gatewayKeyHandler(c *gin.Context) {
	printerID := c.Param("id")

	printers, err := ws.bridge.GetAllPrinterConfigs()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	config, ok := printers[printerID]
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "printer not found"})
		return
	}

	key, err := ws.bridge.GatewayKeyFor(printerID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"printer_id":   printerID,
		"printer_name": config.Name,
		"api_key":      key,
		// Everything the user has to type into the slicer, so the UI can show
		// it without having to know the OctoPrint conventions.
		"host_type": "OctoPrint",
	})
}

// gatewayKeyRegenerateHandler issues a new key for one printer.
//
// POST rather than GET because it changes state: the previous key stops
// working the moment this returns, and any slicer profile still holding it
// will be refused until it is updated. Scoped to one printer deliberately —
// the keys are independent, so revoking a leaked one does not disturb the
// others.
func (ws *WebServer) gatewayKeyRegenerateHandler(c *gin.Context) {
	printerID := c.Param("id")

	printers, err := ws.bridge.GetAllPrinterConfigs()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	config, ok := printers[printerID]
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "printer not found"})
		return
	}

	key, err := ws.bridge.RegenerateGatewayKey(printerID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	log.Printf("🔑 [Gateway] regenerated the API key for %s — the previous key no longer works", config.Name)

	c.JSON(http.StatusOK, gin.H{
		"printer_id":   printerID,
		"printer_name": config.Name,
		"api_key":      key,
		"host_type":    "OctoPrint",
	})
}
