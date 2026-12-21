from agent.memory_extract import (
    assistant_name_status,
    extract_memory,
    extract_memory_with_model,
)


def test_extract_user_alias_without_explicit_remember_word() -> None:
    candidate = extract_memory("以后叫我大帅哥")
    assert candidate is not None
    assert (candidate.key, candidate.value, candidate.category) == (
        "name",
        "大帅哥",
        "addressing",
    )


def test_extract_assistant_name() -> None:
    candidate = extract_memory("以后你就叫袁海军")
    assert candidate is not None
    assert candidate.key == "assistant_name"
    assert candidate.value == "袁海军"


def test_extract_preference() -> None:
    candidate = extract_memory("以后回复简短一点")
    assert candidate is not None
    assert (candidate.key, candidate.value) == ("response_style", "简短")


def test_status_query() -> None:
    assert assistant_name_status("那你记住了吗") is True
    assert assistant_name_status("我今天想吃火锅") is False


def test_model_extraction_validates_structured_response() -> None:
    class Provider:
        def respond(self, _messages):
            return {
                "choices": [
                    {
                        "message": {
                            "content": (
                                '{"should_remember":true,"key":"height",'
                                '"value":"180厘米","category":"profile",'
                                '"confidence":0.94}'
                            )
                        }
                    }
                ]
            }

    candidate = extract_memory_with_model("我身高一米八", Provider())
    assert candidate is not None
    assert (candidate.key, candidate.value, candidate.category) == (
        "height",
        "180厘米",
        "profile",
    )


def test_model_extraction_skips_transient_messages() -> None:
    class Provider:
        def respond(self, _messages):
            raise AssertionError("transient messages should not call the model")

    assert extract_memory_with_model("我今天想吃火锅", Provider()) is None
