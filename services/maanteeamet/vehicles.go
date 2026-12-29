package maanteeamet

import (
	"strings"

	"golang.org/x/net/html"
)

type vehicle struct {
	Plate                   string   `json:"plate"`
	Status                  string   `json:"status"`
	Details                 []string `json:"details"`
	FirstRegistration       string   `json:"first_registration,omitempty"`
	Category                string   `json:"category,omitempty"`
	BodyName                string   `json:"body_name,omitempty"`
	BodyColor               string   `json:"body_color,omitempty"`
	Engine                  string   `json:"engine,omitempty"`
	EnginePower             string   `json:"engine_power,omitempty"`
	Fuel                    string   `json:"fuel,omitempty"`
	Transmission            string   `json:"transmission,omitempty"`
	Drive                   string   `json:"drive,omitempty"`
	RegistrationCertificate string   `json:"registration_certificate,omitempty"`
	RegistrationFee         string   `json:"registration_fee,omitempty"`
	Notices                 []string `json:"notices"`
}

type vehiclesResult struct {
	Vehicles []vehicle `json:"vehicles"`
}

const noVehicleRecordsText = "Ühtegi kirjet ei leitud."

const (
	vehicleLabelFirstRegistration       = "Esmane registreerimine:"
	vehicleLabelCategory                = "Kategooria:"
	vehicleLabelBodyName                = "Kere nimetus:"
	vehicleLabelBodyColor               = "Kere värvus:"
	vehicleLabelEngine                  = "Mootor:"
	vehicleLabelEnginePower             = "Mootori võimsus:"
	vehicleLabelFuel                    = "Kütus:"
	vehicleLabelTransmission            = "Käigukast:"
	vehicleLabelDrive                   = "Veoskeem:"
	vehicleLabelRegistrationCertificate = "Registreerimistunnistus:"
	vehicleLabelRegistrationFee         = "Registreerimistasu:"
)

var vehicleLabels = []string{
	vehicleLabelFirstRegistration,
	vehicleLabelCategory,
	vehicleLabelBodyName,
	vehicleLabelBodyColor,
	vehicleLabelEngine,
	vehicleLabelEnginePower,
	vehicleLabelFuel,
	vehicleLabelTransmission,
	vehicleLabelDrive,
	vehicleLabelRegistrationCertificate,
	vehicleLabelRegistrationFee,
}

func parseVehicles(body []byte) (vehiclesResult, error) {
	root, err := parseHTML(body)
	if err != nil {
		return vehiclesResult{}, err
	}
	containers := findElements(root, func(n *html.Node) bool {
		id := attrValue(n, "id")
		return n.Type == html.ElementNode && (id == "minusoidukid:dataTable" ||
			strings.HasSuffix(id, ":minusoidukid:dataTable"))
	})
	if len(containers) != 1 {
		return vehiclesResult{}, errUnreadableAnswer
	}
	container := containers[0]
	allAssets := findElements(container, func(n *html.Node) bool {
		return isTag(n, "div") && hasClass(n, "asset")
	})
	allAsset2 := findElements(container, func(n *html.Node) bool {
		return isTag(n, "div") && hasClass(n, "asset-2")
	})
	assets := findElements(container, func(n *html.Node) bool {
		return isTag(n, "div") && hasClass(n, "asset") && hasClass(n, "asset-2")
	})
	if len(assets) != len(allAssets) || len(assets) != len(allAsset2) {
		return vehiclesResult{}, errUnreadableAnswer
	}
	if len(assets) == 0 {
		if strings.Contains(normalizeText(textOf(container)), noVehicleRecordsText) {
			return vehiclesResult{Vehicles: make([]vehicle, 0)}, nil
		}
		return vehiclesResult{}, errUnreadableAnswer
	}
	out := make([]vehicle, 0, len(assets))
	for _, asset := range assets {
		headings := findElements(asset, func(n *html.Node) bool { return isTag(n, "h2") })
		if len(headings) != 1 {
			return vehiclesResult{}, errUnreadableAnswer
		}
		plate := normalizeText(textOf(headings[0]))
		if plate == "" {
			return vehiclesResult{}, errUnreadableAnswer
		}
		statuses := findElements(asset, func(n *html.Node) bool {
			return isTag(n, "div") && hasClass(n, "asset-status")
		})
		if len(statuses) != 1 {
			return vehiclesResult{}, errUnreadableAnswer
		}
		status := normalizeText(textOf(statuses[0]))
		if status == "" {
			return vehiclesResult{}, errUnreadableAnswer
		}
		detailNodes := findElements(asset, func(n *html.Node) bool {
			return isTag(n, "div") && hasClass(n, "asset-details")
		})
		if len(detailNodes) != 1 {
			return vehiclesResult{}, errUnreadableAnswer
		}
		paragraphs := findElements(detailNodes[0], func(n *html.Node) bool { return isTag(n, "p") })
		if len(paragraphs) == 0 {
			return vehiclesResult{}, errUnreadableAnswer
		}
		details := make([]string, 0, len(paragraphs))
		for _, p := range paragraphs {
			text := normalizeText(textOf(p))
			if text == "" {
				return vehiclesResult{}, errUnreadableAnswer
			}
			details = append(details, text)
		}
		tables := findElements(asset, func(n *html.Node) bool {
			return isTag(n, "table") && hasClass(n, "soiduk-yldinfo")
		})
		if len(tables) != 1 {
			return vehiclesResult{}, errUnreadableAnswer
		}
		rows, err := labelledRows(tables[0], vehicleLabels)
		if err != nil {
			return vehiclesResult{}, err
		}
		if len(rows) == 0 {
			return vehiclesResult{}, errUnreadableAnswer
		}
		noticesNodes := findElements(asset, func(n *html.Node) bool {
			return isTag(n, "ul") && hasClass(n, "asset-info")
		})
		if len(noticesNodes) != 1 {
			return vehiclesResult{}, errUnreadableAnswer
		}
		notices := make([]string, 0)
		for _, li := range findElements(noticesNodes[0], func(n *html.Node) bool { return isTag(n, "li") }) {
			if text := normalizeText(textOf(li)); text != "" {
				notices = append(notices, text)
			}
		}
		out = append(out, vehicle{
			Plate:                   plate,
			Status:                  status,
			Details:                 details,
			FirstRegistration:       rows[vehicleLabelFirstRegistration],
			Category:                rows[vehicleLabelCategory],
			BodyName:                rows[vehicleLabelBodyName],
			BodyColor:               rows[vehicleLabelBodyColor],
			Engine:                  rows[vehicleLabelEngine],
			EnginePower:             rows[vehicleLabelEnginePower],
			Fuel:                    rows[vehicleLabelFuel],
			Transmission:            rows[vehicleLabelTransmission],
			Drive:                   rows[vehicleLabelDrive],
			RegistrationCertificate: rows[vehicleLabelRegistrationCertificate],
			RegistrationFee:         rows[vehicleLabelRegistrationFee],
			Notices:                 notices,
		})
	}
	return vehiclesResult{Vehicles: out}, nil
}
