// Package httpclient is the Symfony Go equivalent of the HttpClient
// component: a client for calling other services, with the defaults a
// service-to-service call needs and net/http does not give — a timeout, a
// response size limit, errors for 4xx and 5xx answers, retries and a circuit
// breaker.
//
//	stripe, err := httpclient.New(
//		httpclient.WithBaseURI("https://api.stripe.com/v1/"),
//		httpclient.WithBearer(os.Getenv("STRIPE_KEY")),
//		httpclient.WithTimeout(10*time.Second),
//		httpclient.WithRetry(httpclient.DefaultRetry),
//		httpclient.WithCircuitBreaker(httpclient.Breaker{FailureThreshold: 5, OpenFor: 30 * time.Second}),
//	)
//
//	resp, err := stripe.Post(ctx, "charges", httpclient.Form(values), httpclient.IdempotencyKey(orderID))
//	var status *httpclient.StatusError
//	switch {
//	case errors.As(err, &status) && status.Response.StatusCode == 402:
//		// the card was declined: status.Response holds the answer
//	case err != nil:
//		return err // unreachable, timeout, 5xx after retries, circuit open…
//	}
//	var charge Charge
//	err = resp.JSON(&charge)
//
// It is built on net/http: [WithTransport] takes any http.RoundTripper, and
// [MockTransport] is one that answers from a script, for tests
// (Symfony: MockHttpClient).
//
// What differs from Symfony's client: an answer with a status of 400 or more
// is returned as an error at once, instead of an exception thrown when the
// content is read; responses are read entirely in memory, there is no
// streaming; requests are not multiplexed.
package httpclient
