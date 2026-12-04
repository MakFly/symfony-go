package validator

// Error codes carried by [Violation.Code]. They are the UUIDs of the Symfony
// Validator constraints (for example NotBlank::IS_BLANK_ERROR), so clients and
// translations written against Symfony keep working.
const (
	// CodeNotBlankIsBlank is Symfony's NotBlank::IS_BLANK_ERROR.
	CodeNotBlankIsBlank = "c1051bb4-d103-4f74-8988-acbcafc7fdc3"
	// CodeBlankNotBlank is Symfony's Blank::NOT_BLANK_ERROR.
	CodeBlankNotBlank = "183ad2de-533d-4796-a439-6d3c3852b549"
	// CodeNotNullIsNull is Symfony's NotNull::IS_NULL_ERROR.
	CodeNotNullIsNull = "ad32d13f-c3d4-423b-909a-857b961eb720"
	// CodeIsNullNotNull is Symfony's IsNull::NOT_NULL_ERROR.
	CodeIsNullNotNull = "60d2f30b-8cfa-4372-b155-9656634de120"
	// CodeIsTrueNotTrue is Symfony's IsTrue::NOT_TRUE_ERROR.
	CodeIsTrueNotTrue = "2beabf1c-54c0-4882-a928-05249b26e23b"
	// CodeIsFalseNotFalse is Symfony's IsFalse::NOT_FALSE_ERROR.
	CodeIsFalseNotFalse = "d53a91b0-def3-426a-83d7-269da7ab4200"
	// CodeTypeInvalid is Symfony's Type::INVALID_TYPE_ERROR.
	CodeTypeInvalid = "ba785a8c-82cb-4283-967c-3cf342181b40"

	// CodeLengthTooShort is Symfony's Length::TOO_SHORT_ERROR.
	CodeLengthTooShort = "9ff3fdc4-b214-49db-8718-39c315e33d45"
	// CodeLengthTooLong is Symfony's Length::TOO_LONG_ERROR.
	CodeLengthTooLong = "d94b19cc-114f-4f44-9cc4-4138e80a87b9"
	// CodeLengthNotEqual is Symfony's Length::NOT_EQUAL_LENGTH_ERROR.
	CodeLengthNotEqual = "4b6f5c76-22b4-409d-af16-fbe823ba9332"
	// CodeLengthInvalidCharacters is Symfony's Length::INVALID_CHARACTERS_ERROR.
	CodeLengthInvalidCharacters = "35e6a710-aa2e-4719-b58e-24b35749b767"
	// CodeEmailInvalidFormat is Symfony's Email::INVALID_FORMAT_ERROR.
	CodeEmailInvalidFormat = "bd79c0ab-ddba-46cc-a703-a7a4b08de310"
	// CodeURLInvalid is Symfony's Url::INVALID_URL_ERROR.
	CodeURLInvalid = "57c2f299-1154-4870-89bb-ef3b1f5ad229"
	// CodeURLMissingTLD is Symfony's Url::MISSING_TLD_ERROR.
	CodeURLMissingTLD = "8a5d387f-0716-46b4-844b-67367faf435a"
	// CodeRegexFailed is Symfony's Regex::REGEX_FAILED_ERROR.
	CodeRegexFailed = "de1e3db3-5ed4-4941-aae4-59f3667cc3a3"
	// CodeUUIDTooShort is Symfony's Uuid::TOO_SHORT_ERROR.
	CodeUUIDTooShort = "aa314679-dac9-4f54-bf97-b2049df8f2a3"
	// CodeUUIDTooLong is Symfony's Uuid::TOO_LONG_ERROR.
	CodeUUIDTooLong = "494897dd-36f8-4d31-8923-71a8d5f3000d"
	// CodeUUIDInvalidCharacters is Symfony's Uuid::INVALID_CHARACTERS_ERROR.
	CodeUUIDInvalidCharacters = "51120b12-a2bc-41bf-aa53-cd73daf330d0"
	// CodeUUIDInvalidHyphenPlacement is Symfony's Uuid::INVALID_HYPHEN_PLACEMENT_ERROR.
	CodeUUIDInvalidHyphenPlacement = "98469c83-0309-4f5d-bf95-a496dcaa869c"
	// CodeUUIDInvalidVersion is Symfony's Uuid::INVALID_VERSION_ERROR.
	CodeUUIDInvalidVersion = "21ba13b4-b185-4882-ac6f-d147355987eb"
	// CodeUUIDInvalidVariant is Symfony's Uuid::INVALID_VARIANT_ERROR.
	CodeUUIDInvalidVariant = "164ef693-2b9d-46de-ad7f-836201f0c2db"
	// CodeIPInvalid is Symfony's Ip::INVALID_IP_ERROR.
	CodeIPInvalid = "b1b427ae-9f6f-41b0-aa9b-84511fbb3c5b"
	// CodeHostnameInvalid is Symfony's Hostname::INVALID_HOSTNAME_ERROR.
	CodeHostnameInvalid = "7057ffdb-0af4-4f7e-bd5e-e9acfa6d7a2d"
	// CodeJSONInvalid is Symfony's Json::INVALID_JSON_ERROR.
	CodeJSONInvalid = "0789c8ad-2d2b-49a4-8356-e2ce63998504"

	// CodeEqualToNotEqual is Symfony's EqualTo::NOT_EQUAL_ERROR.
	CodeEqualToNotEqual = "478618a7-95ba-473d-9101-cabd45e49115"
	// CodeNotEqualToIsEqual is Symfony's NotEqualTo::IS_EQUAL_ERROR.
	CodeNotEqualToIsEqual = "aa2e33da-25c8-4d76-8c6c-812f02ea89dd"
	// CodeIdenticalToNotIdentical is Symfony's IdenticalTo::NOT_IDENTICAL_ERROR.
	CodeIdenticalToNotIdentical = "2a8cc50f-58a2-4536-875e-060a2ce69ed5"
	// CodeNotIdenticalToIsIdentical is Symfony's NotIdenticalTo::IS_IDENTICAL_ERROR.
	CodeNotIdenticalToIsIdentical = "4aaac518-0dda-4129-a6d9-e216b9b454a0"
	// CodeGreaterThanTooLow is Symfony's GreaterThan::TOO_LOW_ERROR (also used by Positive).
	CodeGreaterThanTooLow = "778b7ae0-84d3-481a-9dec-35fdb64b1d78"
	// CodeGreaterThanOrEqualTooLow is Symfony's GreaterThanOrEqual::TOO_LOW_ERROR (also used by PositiveOrZero).
	CodeGreaterThanOrEqualTooLow = "ea4e51d1-3342-48bd-87f1-9e672cd90cad"
	// CodeLessThanTooHigh is Symfony's LessThan::TOO_HIGH_ERROR (also used by Negative).
	CodeLessThanTooHigh = "079d7420-2d13-460c-8756-de810eeb37d2"
	// CodeLessThanOrEqualTooHigh is Symfony's LessThanOrEqual::TOO_HIGH_ERROR (also used by NegativeOrZero).
	CodeLessThanOrEqualTooHigh = "30fbb013-d015-4232-8b3b-8f3be97a7e14"
	// CodeDivisibleByNotDivisible is Symfony's DivisibleBy::NOT_DIVISIBLE_BY.
	CodeDivisibleByNotDivisible = "6d99d6c3-1464-4ccf-bdc7-14d083cf455c"
	// CodeRangeInvalidCharacters is Symfony's Range::INVALID_CHARACTERS_ERROR.
	CodeRangeInvalidCharacters = "ad9a9798-7a99-4df7-8ce9-46e416a1e60b"
	// CodeRangeNotInRange is Symfony's Range::NOT_IN_RANGE_ERROR.
	CodeRangeNotInRange = "04b91c99-a946-4221-afc5-e65ebac401eb"
	// CodeRangeTooHigh is Symfony's Range::TOO_HIGH_ERROR.
	CodeRangeTooHigh = "2d28afcb-e32e-45fb-a815-01c431a86a69"
	// CodeRangeTooLow is Symfony's Range::TOO_LOW_ERROR.
	CodeRangeTooLow = "76454e69-502c-46c5-9643-f447d837c4d5"

	// CodeChoiceNoSuchChoice is Symfony's Choice::NO_SUCH_CHOICE_ERROR.
	CodeChoiceNoSuchChoice = "8e179f1b-97aa-4560-a02f-2a8b42e49df7"
	// CodeChoiceTooFew is Symfony's Choice::TOO_FEW_ERROR.
	CodeChoiceTooFew = "11edd7eb-5872-4b6e-9f12-89923999fd0e"
	// CodeChoiceTooMany is Symfony's Choice::TOO_MANY_ERROR.
	CodeChoiceTooMany = "9bd98e49-211c-433f-8630-fd1c2d0f08c3"
	// CodeCountTooFew is Symfony's Count::TOO_FEW_ERROR.
	CodeCountTooFew = "bef8e338-6ae5-4caf-b8e2-50e7b0579e69"
	// CodeCountTooMany is Symfony's Count::TOO_MANY_ERROR.
	CodeCountTooMany = "756b1212-697c-468d-a9ad-50dd783bb169"
	// CodeCountNotEqual is Symfony's Count::NOT_EQUAL_COUNT_ERROR.
	CodeCountNotEqual = "9fe5d43f-3784-4ece-a0e1-473fc02dadbc"
	// CodeCountNotDivisibleBy is Symfony's Count::NOT_DIVISIBLE_BY_ERROR.
	CodeCountNotDivisibleBy = CodeDivisibleByNotDivisible
	// CodeUniqueIsNotUnique is Symfony's Unique::IS_NOT_UNIQUE.
	CodeUniqueIsNotUnique = "7911c98d-b845-4da0-94b7-a8dac36bc55a"

	// CodeDateInvalidFormat is Symfony's Date::INVALID_FORMAT_ERROR.
	CodeDateInvalidFormat = "69819696-02ac-4a99-9ff0-14e127c4d1bc"
	// CodeDateInvalidDate is Symfony's Date::INVALID_DATE_ERROR.
	CodeDateInvalidDate = "3c184ce5-b31d-4de7-8b76-326da7b2be93"
	// CodeDateTimeInvalidFormat is Symfony's DateTime::INVALID_FORMAT_ERROR.
	CodeDateTimeInvalidFormat = "1a9da513-2640-4f84-9b6a-4d99dcddc628"
	// CodeDateTimeInvalidDate is Symfony's DateTime::INVALID_DATE_ERROR.
	CodeDateTimeInvalidDate = "d52afa47-620d-4d99-9f08-f4d85b36e33c"
	// CodeDateTimeInvalidTime is Symfony's DateTime::INVALID_TIME_ERROR.
	CodeDateTimeInvalidTime = "5e797c9d-74f7-4098-baa3-94390c447b27"
	// CodeTimeInvalidFormat is Symfony's Time::INVALID_FORMAT_ERROR.
	CodeTimeInvalidFormat = "9d27b2bb-f755-4fbf-b725-39b1edbdebdf"
	// CodeTimeInvalidTime is Symfony's Time::INVALID_TIME_ERROR.
	CodeTimeInvalidTime = "8532f9e1-84b2-4d67-8989-0818bc38533b"

	// CodeAtLeastOneOf is Symfony's AtLeastOneOf::AT_LEAST_ONE_OF_ERROR.
	CodeAtLeastOneOf = "f27e6d6c-261a-4056-b391-6673a623531c"
)
