# OpenAI Chat Completions provider extension (also the base for
# openai-compatible servers). Config is validated from capability.yaml.


def _err(r):
    body = r.get("body", "")
    if len(body) > 800:
        body = body[:800]
    fail("llm provider: status " + str(r["status"]) + ": " + body)


def _format_tools(tools):
    out = []
    for t in tools:
        out.append({
            "type": "function",
            "function": {
                "name": t["name"],
                "description": t.get("description", ""),
                "parameters": t.get("parameters", {"type": "object", "properties": {}}),
            },
        })
    return out


def _format_tool_choice(tc):
    if type(tc) == "dict" and "name" in tc:
        return {"type": "function", "function": {"name": tc["name"]}}
    return tc


def _format_messages(messages):
    out = []
    for m in messages:
        role = m.get("role", "user")
        if role == "tool":
            content = m.get("content", "")
            if type(content) != "string":
                content = json.encode(content)
            out.append({
                "role": "tool",
                "tool_call_id": m.get("tool_call_id", ""),
                "content": content,
            })
        elif role == "assistant" and m.get("tool_calls"):
            tcs = []
            for tc in m["tool_calls"]:
                args = tc.get("arguments", {})
                if type(args) != "string":
                    args = json.encode(args)
                tcs.append({
                    "id": tc.get("id", ""),
                    "type": "function",
                    "function": {"name": tc["name"], "arguments": args},
                })
            out.append({
                "role": "assistant",
                "content": m.get("content", "") or None,
                "tool_calls": tcs,
            })
        else:
            out.append(m)
    return out


def _options(options):
    out = {}
    if options != None:
        for k in options:
            if k == "max_output_tokens":
                out["max_tokens"] = options[k]
            elif k == "tools":
                out["tools"] = _format_tools(options[k])
            elif k == "tool_choice":
                out["tool_choice"] = _format_tool_choice(options[k])
            else:
                out[k] = options[k]
    return out


def _auth():
    key = config["api_key"]
    if key == "":
        return {}
    return {"Authorization": "Bearer " + key}


def _chat(messages, model, extra=None):
    body = {"model": model, "messages": messages}
    if extra != None:
        for k in extra:
            body[k] = extra[k]
    r = net.post(url=config["base_url"] + "/chat/completions",
                 body=json.encode(body), headers=_auth(),
                 content_type="application/json")
    if r["status"] < 200 or r["status"] >= 300:
        _err(r)
    return json.decode(r["body"])


def _check_schema(v, schema):
    t = schema.get("type")
    if t == "object" and type(v) != "dict":
        fail("structured output: expected object")
    elif t == "array" and type(v) != "list":
        fail("structured output: expected array")
    elif t == "string" and type(v) != "string":
        fail("structured output: expected string")
    elif t == "number" and type(v) not in ["int", "float"]:
        fail("structured output: expected number")
    elif t == "integer" and type(v) != "int":
        fail("structured output: expected integer")
    elif t == "boolean" and type(v) != "bool":
        fail("structured output: expected boolean")
    if t == "object":
        for req in schema.get("required", []):
            if req not in v:
                fail("structured output: missing required key " + req)


def _decode(text):
    t = text.strip()
    if t.startswith("```"):
        lines = t.split("\n")
        if len(lines) > 2 and lines[-1].strip() == "```":
            t = "\n".join(lines[1:-1])
    return json.decode(t.strip())


def respond(messages, model, options=None):
    d = _chat(_format_messages(messages), model, _options(options))
    c = d["choices"][0]
    msg = c["message"]
    u = d.get("usage", {})
    calls = []
    for tc in msg.get("tool_calls") or []:
        fn = tc.get("function", {})
        raw_args = fn.get("arguments", "{}")
        args = json.decode(raw_args) if type(raw_args) == "string" else raw_args
        calls.append({
            "id": tc.get("id", ""),
            "name": fn.get("name", ""),
            "arguments": args,
        })
    fr = "tool_calls" if len(calls) > 0 else c.get("finish_reason", "")
    return {
        "text": msg.get("content") or "",
        "tool_calls": calls,
        "finish_reason": fr,
        "usage": {
            "input_tokens": u.get("prompt_tokens", 0),
            "output_tokens": u.get("completion_tokens", 0),
        },
    }


def structured(messages, schema, model, options=None):
    opts = _options(options)
    if config["json_schema"]:
        extra = {"response_format": {
            "type": "json_schema",
            "json_schema": {"name": "output", "schema": schema},
        }}
        for k in opts:
            extra[k] = opts[k]
        d = _chat(messages, model, extra)
        v = _decode(d["choices"][0]["message"]["content"])
    else:
        fixed = [x for x in messages]
        fixed.append({"role": "user", "content":
            "Respond with ONLY a JSON value conforming to this schema, " +
            "no prose, no code fences: " + json.encode(schema)})
        d = _chat(fixed, model, opts)
        v = _decode(d["choices"][0]["message"]["content"])
    _check_schema(v, schema)
    return v


_streams = stream


def stream(messages, model, options=None):
    body = {"model": model, "messages": messages,
            "stream_options": {"include_usage": True}}
    opts = _options(options)
    for k in opts:
        if k == "stream_options" and type(opts[k]) == "dict":
            for kk in opts[k]:
                body["stream_options"][kk] = opts[k][kk]
        elif k != "stream":
            body[k] = opts[k]
    body["stream"] = True  # streaming cannot be disabled via options
    hdrs = dict(_auth())
    hdrs["Content-Type"] = "application/json"
    resp = net.stream("POST", config["base_url"] + "/chat/completions",
                      body=json.encode(body), headers=hdrs)
    if resp["status"] < 200 or resp["status"] >= 300:
        resp["body"].close()
        fail("llm provider: status " + str(resp["status"]))
    ct = resp["headers"].get("Content-Type") or ""
    if ct.split(";", 1)[0].strip().lower() != "text/event-stream":
        resp["body"].close()
        fail("llm provider: unexpected response content type")
    events = _streams.sse(resp["body"])
    state = {"done": False, "finish": "", "usage": None}

    def nxt():
        if state["done"]:
            return (False, None)
        while True:
            has, ev = events.next()
            if not has:
                fail("llm provider: stream ended before [DONE]")
            data = ev["data"]
            if data == "[DONE]":
                if state["finish"] == "":
                    fail("llm provider: missing finish_reason")
                state["done"] = True
                events.close()
                return (True, {"type": "done",
                               "finish_reason": state["finish"],
                               "usage": state["usage"]})
            d = json.decode(data)
            if d.get("error"):
                fail("llm provider: stream error")
            u = d.get("usage")
            if type(u) == "dict":
                state["usage"] = {"input_tokens": u.get("prompt_tokens"),
                                  "output_tokens": u.get("completion_tokens")}
            ch = d.get("choices", [])
            if len(ch) == 0:
                continue
            c = ch[0]
            fr = c.get("finish_reason")
            if fr != None and fr != "":
                if fr in ["tool_calls", "function_call"]:
                    fail("llm provider: tool calls are not supported in streaming")
                state["finish"] = fr
            delta = c.get("delta", {})
            if delta.get("tool_calls") != None or delta.get("function_call") != None:
                fail("llm provider: tool calls are not supported in streaming")
            txt = delta.get("content")
            if txt != None and txt != "":
                return (True, {"type": "text_delta", "text": txt})

    return _streams.new(nxt)
