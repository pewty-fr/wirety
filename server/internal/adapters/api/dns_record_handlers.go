package api

import (
	"net/http"

	"wirety/internal/domain/network"

	"github.com/gin-gonic/gin"
)

// DNS records of any type, in any zone, that belong to a network: the jump
// peers' DNS servers answer them in place of the public DNS.

// ListZoneRecords godoc
//
//	@Summary		List DNS records
//	@Description	List the DNS records of any type, in any zone, of a network (admin only)
//	@Tags			dns
//	@Produce		json
//	@Param			networkId	path		string	true	"Network ID"
//	@Success		200			{array}		network.DNSRecord
//	@Failure		403			{object}	map[string]string
//	@Failure		404			{object}	map[string]string
//	@Router			/networks/{networkId}/dns/records [get]
//	@Security		BearerAuth
func (h *Handler) ListZoneRecords(c *gin.Context) {
	records, err := h.dnsService.ListZoneRecords(c.Request.Context(), c.Param("networkId"))
	if err != nil {
		c.JSON(serviceErrorStatus(err), gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, records)
}

// GetZoneRecord godoc
//
//	@Summary		Get a DNS record
//	@Description	Get a DNS record of any type of a network (admin only)
//	@Tags			dns
//	@Produce		json
//	@Param			networkId	path		string	true	"Network ID"
//	@Param			recordId	path		string	true	"DNS record ID"
//	@Success		200			{object}	network.DNSRecord
//	@Failure		403			{object}	map[string]string
//	@Failure		404			{object}	map[string]string
//	@Router			/networks/{networkId}/dns/records/{recordId} [get]
//	@Security		BearerAuth
func (h *Handler) GetZoneRecord(c *gin.Context) {
	record, err := h.dnsService.GetZoneRecord(c.Request.Context(), c.Param("networkId"), c.Param("recordId"))
	if err != nil {
		c.JSON(serviceErrorStatus(err), gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, record)
}

// CreateZoneRecord godoc
//
//	@Summary		Create a DNS record
//	@Description	Declare a DNS record of any type, in the network's zone or in any other one, public zones included, to override what the public DNS says about a name (admin only). The value is in zone file format, e.g. "10 mail.example.com" for an MX record, with names written in full (a name of one label is refused) and "@" for the record's zone.
//	@Tags			dns
//	@Accept			json
//	@Produce		json
//	@Param			networkId	path		string						true	"Network ID"
//	@Param			record		body		network.DNSRecordRequest	true	"DNS record"
//	@Success		201			{object}	network.DNSRecord
//	@Failure		400			{object}	map[string]string
//	@Failure		403			{object}	map[string]string
//	@Failure		404			{object}	map[string]string
//	@Failure		409			{object}	map[string]string
//	@Router			/networks/{networkId}/dns/records [post]
//	@Security		BearerAuth
func (h *Handler) CreateZoneRecord(c *gin.Context) {
	var req network.DNSRecordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	record, err := h.dnsService.CreateZoneRecord(c.Request.Context(), c.Param("networkId"), &req)
	if err != nil {
		c.JSON(serviceErrorStatus(err), gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusCreated, record)
}

// UpdateZoneRecord godoc
//
//	@Summary		Replace a DNS record
//	@Description	Replace the zone, name, type, value and TTL of a DNS record of a network (admin only)
//	@Tags			dns
//	@Accept			json
//	@Produce		json
//	@Param			networkId	path		string						true	"Network ID"
//	@Param			recordId	path		string						true	"DNS record ID"
//	@Param			record		body		network.DNSRecordRequest	true	"DNS record"
//	@Success		200			{object}	network.DNSRecord
//	@Failure		400			{object}	map[string]string
//	@Failure		403			{object}	map[string]string
//	@Failure		404			{object}	map[string]string
//	@Failure		409			{object}	map[string]string
//	@Router			/networks/{networkId}/dns/records/{recordId} [put]
//	@Security		BearerAuth
func (h *Handler) UpdateZoneRecord(c *gin.Context) {
	var req network.DNSRecordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	record, err := h.dnsService.UpdateZoneRecord(c.Request.Context(), c.Param("networkId"), c.Param("recordId"), &req)
	if err != nil {
		c.JSON(serviceErrorStatus(err), gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, record)
}

// DeleteZoneRecord godoc
//
//	@Summary		Delete a DNS record
//	@Description	Delete a DNS record of any type of a network (admin only)
//	@Tags			dns
//	@Param			networkId	path	string	true	"Network ID"
//	@Param			recordId	path	string	true	"DNS record ID"
//	@Success		204
//	@Failure		403	{object}	map[string]string
//	@Failure		404	{object}	map[string]string
//	@Router			/networks/{networkId}/dns/records/{recordId} [delete]
//	@Security		BearerAuth
func (h *Handler) DeleteZoneRecord(c *gin.Context) {
	if err := h.dnsService.DeleteZoneRecord(c.Request.Context(), c.Param("networkId"), c.Param("recordId")); err != nil {
		c.JSON(serviceErrorStatus(err), gin.H{"error": err.Error()})
		return
	}
	c.Status(http.StatusNoContent)
}
