package api

import (
	"errors"
	"github.com/CatMsg/NovaPanel/service"
	"github.com/gin-gonic/gin"
	"strconv"
)

func handleCapture(c *gin.Context, action string) {
	c.Header("Cache-Control", "no-store")
	tracker := service.ActivityTracker()
	if tracker == nil {
		jsonObj(c, nil, errors.New("core is not running"))
		return
	}
	switch action {
	case "start":
		seconds, _ := strconv.Atoi(c.PostForm("seconds"))
		kib, _ := strconv.Atoi(c.PostForm("kib"))
		if err := tracker.StartCapture(c.PostForm("user"), seconds, kib); err != nil {
			jsonObj(c, nil, err)
			return
		}
	case "status", "stop", "clear", "export":
	default:
		jsonObj(c, nil, errors.New("invalid capture action"))
		return
	}
	v, data := tracker.Capture(action)
	if action == "export" {
		if len(data) == 0 {
			c.Status(404)
			return
		}
		c.Header("Content-Disposition", `attachment; filename="novapanel-summary.pcap"`)
		c.Data(200, "application/vnd.tcpdump.pcap", data)
		return
	}
	jsonObj(c, v, nil)
}
