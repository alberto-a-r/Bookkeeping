// Package rates fetches published exchange rates.
package rates

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
	_ "time/tzdata" // the container image has no timezone database
)

var santiago = func() *time.Location {
	loc, err := time.LoadLocation("America/Santiago")
	if err != nil {
		panic(err)
	}
	return loc
}()

// series names on mindicador.cl, a free mirror of the Banco Central de Chile
// values: dólar observado, euro and UF, all in pesos.
var series = map[string]string{"USD": "dolar", "EUR": "euro", "UF": "uf"}

var client = &http.Client{Timeout: 20 * time.Second}

// Mindicador returns one year of daily values for a currency, in CLP, keyed
// by calendar date. Only the currency code and year leave the server.
func Mindicador(ctx context.Context, code string, year int) (map[time.Time]string, error) {
	name, ok := series[code]
	if !ok {
		return nil, fmt.Errorf("no published rate for %s", code)
	}
	url := "https://mindicador.cl/api/" + name + "/" + strconv.Itoa(year)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "finance-app")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach mindicador.cl for %s %d: %v", code, year, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mindicador.cl answered %s for %s %d", resp.Status, code, year)
	}
	var body struct {
		Serie []struct {
			Fecha string      `json:"fecha"`
			Valor json.Number `json:"valor"`
		} `json:"serie"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 2<<20))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil {
		return nil, fmt.Errorf("mindicador.cl sent an unreadable answer for %s %d", code, year)
	}
	out := make(map[time.Time]string, len(body.Serie))
	for _, p := range body.Serie {
		t, err := time.Parse(time.RFC3339, p.Fecha)
		if err != nil {
			continue
		}
		y, m, d := t.In(santiago).Date()
		if v := p.Valor.String(); v != "" && v != "0" {
			out[time.Date(y, m, d, 0, 0, 0, 0, time.UTC)] = v
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("mindicador.cl has no %s values for %d", code, year)
	}
	return out, nil
}
