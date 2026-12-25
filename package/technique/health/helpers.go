package health

// Up reports a healthy dependency.
func Up(key string, details map[string]any) IndicatorResult {
	return IndicatorResult{Key: key, Up: true, Details: details}
}

// Down reports an unhealthy dependency.
func Down(key string, err error, details map[string]any) IndicatorResult {
	r := IndicatorResult{Key: key, Up: false, Details: details}
	if err != nil {
		r.Error = err.Error()
	}
	return r
}
