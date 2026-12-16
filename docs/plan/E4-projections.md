# E4 projections

Written by SENIOR for E4-S1. The CODER copies from this file and does not choose fields.

Every fixture is `services/health/testdata/<name>.json`; every portal body is `{"result": ...}` except `current-user`, which is the object itself. A tool works on the value of `result`.

`pick(v, paths...)` keeps only the listed paths. A path is dot-separated keys; `a[].b` means key `b` of every element of array `a`. A path that names an object or an array keeps all of it. A key that is absent is skipped; a key that is present with `null` is kept as `null`. When `v` itself is an array, the paths apply to every element.

The expected files in `services/health/testdata/expected/` were produced with exactly these paths. A test compares JSON values, not bytes.

List tools return the list envelope of contracts section 7; their `OutputSchema` is the same for all of them:

```json
{"type": "object", "properties": {"items": {"type": "array", "items": {"type": "object"}}, "total": {"type": "integer"}, "offset": {"type": "integer"}, "complete": {"type": "boolean"}, "next_offset": {"type": "integer"}}, "required": ["items", "total", "offset", "complete"]}
```

A tool that makes several calls returns one object with one key per call, named after the endpoint; the value is the projected `result` of that call.

## `appointments`

Result: one object with these keys. Arguments: `months_back` (0 to 60, default 12) and `months_ahead` (0 to 24, default 12).

### key `appointments`

Fixture: `appointments.json`. The value of `result`, unprojected. The fixture holds no data (`[]`): the value is returned as the portal sent it, without `pick`.

### key `digital-registry-appointments`

Fixture: `digital-registry-appointments.json`. The query parameters `dateFrom` and `dateTo` are `today - months_back` and `today + months_ahead` in `YYYY-MM-DD` form, from `op.Now`.

One item is one element of `result`:

- `time`: `effectiveTime`
- `practitioner`: `performerNameGiven` + " " + `performerNameFamily`
- `place`: `locationName`
- `address`: `address.streetAddressLine` + ", " + `address.city`; parts that are null or empty are left out
- `service`: `serviceDefinition`
- `status`: `status`

`idRoot`, `idExtension`, `patientId` and the priority fields are not returned.

Expected: `expected/appointments.json`. `OutputSchema`:

```json
{"type": "object", "properties": {"appointments": {}, "digital-registry-appointments": {}}, "required": ["appointments", "digital-registry-appointments"]}
```

## `referrals`

Fixture: `referrals.json`. One item is one element of `result`.

Paths kept in every item:

- `idRoot`
- `idExtension`
- `documentCode`
- `dateCreated`
- `serviceCode`
- `displayName`
- `validFrom`
- `validUntil`
- `status`
- `performer`
- `isBookableReferral`
- `isExpired`

Expected: `expected/referrals.json`. `OutputSchema`: the list schema above.

## `prescriptions`

Fixture: `prescriptions.json`. One item is one element of `result`.

Paths kept in every item:

- `prescriptionMeta.id`
- `prescriptionMeta.status`
- `prescriptionMeta.type`
- `prescriptionMeta.created`
- `prescriptionMeta.validFrom`
- `prescriptionMeta.validUntil`
- `prescriptionMeta.frequency`
- `prescriptionMeta.mandate`
- `creator.name`
- `creator.specialityCode`
- `creator.legalEntityName`
- `treatment.activeIngredients[].ingredientName`
- `treatment.activeIngredients[].amount`
- `treatment.diagnosis`
- `treatment.thirdLevelRhkDiagnosis`
- `treatment.explanations`
- `treatment.pharmaceuticalFormName`
- `treatment.usageInfo`
- `treatment.atcCode`
- `issued.issuedMedicationExtended[].medicationName`
- `issued.issuedMedicationExtended[].medicationAmount.medicationCount`
- `issued.issuedMedicationExtended[].medicationAmount.medicationUnit`
- `issued.issuedMedicationExtended[].medicationAmount.leftOverCount`
- `issued.issuedMedicationExtended[].medicationAmount.leftOverUnit`
- `issued.issuedDate`
- `treatmentLength`
- `prescribedAmount`
- `medicine`

Expected: `expected/prescriptions.json`. `OutputSchema`: the list schema above.

## `history`

Fixture: `health-history.json`. One item is one element of `result`.

Paths kept in every item:

- `theme`
- `code`
- `organizationName`
- `effectiveTime`
- `diseases`
- `repeatedImmunization`
- `analyses`
- `diagnosticReportResults`
- `diagnosticReportResults`
- `operations`
- `diagnoses`
- `diseases[].code`
- `diseases[].displayName`
- `diagnoses`

After the projection the portal's `id` object is replaced by two strings and is not returned itself:

- `record_id`: standard padded Base64 (`base64.StdEncoding`) of `id.root + "_" + id.extension`;
- `record_kind`: `examination` when `theme` is `DIAGNOSTIC_REPORTS`, `ambulance` when it is `AMBULANCE`, and `epicrisis` for every other theme, including themes this code has never seen.

An item whose `id` is missing, or whose `root` or `extension` is not a non-empty string, gets neither field and is still listed.

Expected: `expected/history.json`. `OutputSchema`: the list schema above.

## `record`

One document. Arguments `id` and `kind`. The value projected is `result`.

### kind `examination`

Fixture: `health-history-item.examination.json`. Expected: `expected/record.examination.json`. Paths kept:

- `examinationReports`
- `decision`
- `comments`
- `author.name`
- `author.speciality`
- `author.organization.name`
- `generalInfo.effectiveTime`
- `generalInfo.id`

### kind `ambulance`

Fixture: `health-history-item.ambulance.json`. Expected: `expected/record.ambulance.json`. Paths kept:

- `emergencyMessageTime`
- `emergencyArrivalTime`
- `mainCause`
- `outerCauses`
- `visitResult`
- `rejection`
- `anamneses`
- `injury`
- `timeCritical`
- `patientObjectiveStates`
- `ambulanceDrugs`
- `hasBeenRevived`
- `performedProcedures`
- `poison`
- `author.name`
- `author.speciality`
- `author.organization.name`
- `generalInfo.effectiveTime`
- `generalInfo.id`

### kind `epicrisis`

Fixture: `health-history-item.epicrisis.json`. Expected: `expected/record.epicrisis.json`. Paths kept:

- `illnessType`
- `hospitalPeriod`
- `visitStatus`
- `mainDiagnoses`
- `outerCauses`
- `hospitalDepartment`
- `summary`
- `anamneses`
- `treatmentRecommendations`
- `dischargeCondition`
- `objectiveFinds`
- `metrics`
- `healthBehaviors`
- `healthOverviews`
- `tools`
- `fallInjuries`
- `safetyMeasures`
- `allergies`
- `surgeries`
- `procedures`
- `analyses`
- `immunizations`
- `drugs`
- `drugSchemas`
- `sickLeaves`
- `author.name`
- `author.speciality`
- `author.organization.name`
- `generalInfo.effectiveTime`
- `generalInfo.id`

The arguments `id` and `kind` are the `record_id` and `record_kind` of a `history` item, passed unchanged. The three entries of `health-history.json` have the themes `DIAGNOSTIC_REPORTS`, `RECEPTION` and `AMBULANCE`; they are read with the kinds `examination`, `epicrisis` and `ambulance`. The portal answers 200 to any of the three media types for any document, so a wrong `kind` is not an error: it returns a different, mostly empty, document. When the portal answers 400 to `health-history-item`, the tool returns `bad_request` with the text `unknown id: pass record_id of a history item unchanged`; the id is never included in the error. Every other status keeps its present code.

`OutputSchema`: `{"type":"object"}`.

## `immunizations`

Result: one object with these keys.

### key `immunizations`

Fixture: `immunizations.json`. Paths kept:

- `diseases[].code`
- `diseases[].displayName`
- `immunizationDate`
- `preparation`
- `doseQuantity`
- `sequenceNumber`
- `nextImmunizationFrom`
- `performerName`
- `doctorName`
- `organizationName`
- `repeatedImmunization`

### key `immunization-recommendations`

Fixture: `immunization-recommendations.json`. Paths kept:

- `diseases[].code`
- `diseases[].displayName`
- `nextImmunizationDate`
- `reasonCode`
- `diagnoses`
- `diagnoses`

Expected: `expected/immunizations.json`. `OutputSchema`:

```json
{"type": "object", "properties": {"immunizations": {}, "immunization-recommendations": {}}, "required": ["immunizations", "immunization-recommendations"]}
```

## `benefits`

Result: one object with these keys.

### key `dental-benefit`

Fixture: `dental-benefit.json`. Paths kept:

- `insurance`
- `benefitLevel`
- `balance`
- `validFrom`
- `validUntil`

### key `dental-prosthesis-benefit`

Fixture: `dental-prosthesis-benefit.json`. The fixture holds no data (`null`): the value is returned as the portal sent it, without `pick`.

### key `blood-type`

Fixture: `blood-type.json`. Paths kept:

- `bloodType`
- `rhd`

Expected: `expected/benefits.json`. `OutputSchema`:

```json
{"type": "object", "properties": {"dental-benefit": {}, "dental-prosthesis-benefit": {}, "blood-type": {}}, "required": ["dental-benefit", "dental-prosthesis-benefit", "blood-type"]}
```

## `dental`

Result: one object with these keys.

### key `dental`

Fixture: `dental.json`. Paths kept:

- `code`
- `statuses`
- `toothType`
- `toothPlacement`

### key `dental-visits`

Fixture: `dental-visits.json`. Paths kept:

- `effectiveTime`
- `doctor`
- `organizationName`

Expected: `expected/dental.json`. `OutputSchema`:

```json
{"type": "object", "properties": {"dental": {}, "dental-visits": {}}, "required": ["dental", "dental-visits"]}
```

## `work`

Result: one object with these keys.

### key `work-incapacity`

Fixture: `work-incapacity.json`. Paths kept:

- `metadata`
- `workIncapacities[].id`
- `workIncapacities[].periodStart`
- `workIncapacities[].periodEnd`
- `workIncapacities[].periodInDays`
- `workIncapacities[].closedAt`
- `workIncapacities[].type`
- `workIncapacities[].reason`
- `workIncapacities[].status`
- `workIncapacities[].benefit.compensatedDays`
- `workIncapacities[].benefit.compensatedPayDifferenceDays`
- `workIncapacities[].benefit.compensationRate`
- `workIncapacities[].benefit.dailyBenefit`
- `workIncapacities[].benefit.dailyIncomeWithCompensation`
- `workIncapacities[].benefit.monthlyIncome`
- `workIncapacities[].benefit.paymentAmount`
- `workIncapacities[].benefit.paymentDate`
- `workIncapacities[].benefit.totalAmountWithIncomeTax`
- `workIncapacities[].benefit.incomeTaxAmount`
- `workIncapacities[].benefit.withheldCorrectionAmount`
- `workIncapacities[].easierWork`
- `workIncapacities[].healthCareProviderName`
- `workIncapacities[].doctorName`
- `workIncapacities[].countOfDocuments`

### key `work-ability`

Fixture: `work-ability.json`. The fixture holds no data (`[]`): the value is returned as the portal sent it, without `pick`.

Expected: `expected/work.json`. `OutputSchema`:

```json
{"type": "object", "properties": {"work-incapacity": {}, "work-ability": {}}, "required": ["work-incapacity", "work-ability"]}
```

## `profile`

Result: one object with these keys.

### key `practitioner`

Fixture: `practitioner.json`. Paths kept:

- `insured`
- `insuredUntil`
- `practitionerName`
- `practitionerCode`
- `practitionerListName`
- `organizationName`
- `organizationRegCode`
- `platform.name`
- `platform.code`
- `platform.url`
- `contacts`

### key `contact-details`

Fixture: `contact-details.json`. Paths kept:

- `redirectEmailAddress`
- `status`

### key `ehic`

Fixture: `ehic.json`. Paths kept:

- `insuranceValidUntil`
- `cards[].number`
- `cards[].validFrom`
- `cards[].validUntil`
- `cards[].status`
- `euInsurance`

Expected: `expected/profile.json`. `OutputSchema`:

```json
{"type": "object", "properties": {"practitioner": {"type": "object", "properties": {"insured": {"type": ["boolean", "null"]}, "insuredUntil": {"type": ["string", "null"]}, "practitionerName": {"type": ["string", "null"]}, "practitionerCode": {"type": ["string", "null"]}, "practitionerListName": {"type": ["string", "null"]}, "organizationName": {"type": ["string", "null"]}, "organizationRegCode": {"type": ["string", "null"]}, "platform": {"type": ["object", "null"], "properties": {"name": {"type": ["string", "null"]}, "code": {"type": ["string", "null"]}, "url": {"type": ["string", "null"]}}}, "contacts": {"type": ["array", "null"], "items": {"type": "object"}}, "error": {"type": "string"}}}, "contact-details": {}, "ehic": {}}, "required": ["practitioner", "contact-details", "ehic"]}
```

The practitioner fields keep a portal `null` as `null`, so `insured`, `insuredUntil`, `contacts`, `platform` and the practitioner strings (including the platform strings) accept `null` in the schema. `error` is written by the tool itself and is never `null`, so it stays a string.

`practitioner.contacts` is the family doctor's public phone and address and is kept. `contact-details` answers 403 when the subject is a represented child: the tool classifies each call through the core, so a refused part becomes `{"error":"resource_denied"}` under its own key while the other parts are still returned. A dead session still fails the whole tool as `not_connected`.

## `certificates`

Without `id`: the cards of `quicklinks`. Fixture: `quicklinks.json`. The result is `{"cards": [...]}` with the projected cards. Expected: `expected/certificates.json`. Paths kept in every card:

- `type`
- `healthCertificate`
- `workAbility`
- `workIncapacity`
- `healthHistory`
- `europeanHealthInsuranceCard`
- `voluntaryInsurance`
- `advancedHealthcareDirective`

The id to pass back is `root + "_" + extension` of `healthCertificate.id` of the card whose `healthCertificate` is not null.

With `id`: one document. Fixture: `health-certificate.json`. Expected: `expected/certificates.id.json`. Paths kept in `result`:

- `certificate.id`
- `certificate.status`
- `certificate.validFrom`
- `certificate.validUntil`
- `certificate.creationTime`
- `certificate.person.name`
- `certificate.person.organization`
- `certificate.declarationStatus`
- `certificate.declarationId`
- `certificate.declarationFilledCode`
- `certificate.diagnoses[].date`
- `certificate.diagnoses[].code`
- `certificate.diagnoses[].name`
- `certificate.diagnoses[].contraindications`
- `certificate.prescriptions`
- `certificate.operations`
- `certificate.analyses.findings[].date`
- `certificate.analyses.findings[].name`
- `certificate.analyses.findings[].description`
- `certificate.analyses.findings[].result`
- `certificate.analyses.findings[].areasOfUse`
- `certificate.analyses.findings[].subAnalyses[].date`
- `certificate.analyses.findings[].subAnalyses`
- `certificate.analyses.findings[].subAnalyses[].name`
- `certificate.analyses.findings[].subAnalyses[].description`
- `certificate.analyses.findings[].subAnalyses[].result`
- `certificate.analyses.findings[].subAnalyses[].areasOfUse`
- `certificate.analyses.findings[].subAnalyses[].subAnalyses`
- `certificate.analyses.indicators[].date`
- `certificate.analyses.indicators[].name`
- `certificate.analyses.indicators[].description`
- `certificate.analyses.indicators[].result`
- `certificate.analyses.indicators[].areasOfUse`
- `certificate.analyses.indicators[].subAnalyses`
- `certificate.objectiveFindings[].date`
- `certificate.objectiveFindings[].name`
- `certificate.objectiveFindings[].description`
- `certificate.objectiveFindings[].result`
- `certificate.objectiveFindings[].areasOfUse`
- `certificate.objectiveFindings[].subAnalyses`
- `certificate.functions[].date`
- `certificate.functions[].name`
- `certificate.functions[].description`
- `certificate.functions[].result`
- `certificate.functions[].areasOfUse`
- `certificate.functions[].subAnalyses`
- `decisions[].id`
- `decisions[].status`
- `decisions[].areaOfUse`
- `decisions[].decision`
- `decisions[].validFrom`
- `decisions[].validUntil`
- `decisions[].patient.name`
- `decisions[].patient.organization`
- `decisions[].author`
- `decisions[].organization.name`
- `declaration.id`
- `declaration.status`
- `declaration.validFrom`
- `declaration.validUntil`
- `declaration.person.name`
- `declaration.person.organization`
- `declaration.dataEnterer.name`
- `declaration.dataEnterer.organization`
- `declaration.author.name`
- `declaration.author.organization`
- `declaration.sections[].code`
- `declaration.sections[].name`
- `declaration.sections[].answers`
- `declaration.sections[].relatedProcedures`
- `declaration.sections[].relatedProcedures[].type`
- `declaration.sections[].relatedProcedures[].code`
- `declaration.sections[].relatedProcedures[].name`
- `declaration.sections[].relatedProcedures[].start`
- `declaration.sections[].relatedProcedures[].end`

`OutputSchema`: `{"type":"object"}`.

The fixture is smaller than `tara.ResultLimit`. For the "document too large" rule, the test builds its own oversized body (for example the fixture with one text field padded past the limit); it does not need a bigger fixture.

## `overview`

Result: one object with these keys.

### key `current-user`

Fixture: `current-user.json`. Paths kept:

- `name`
- `permissions`
- `representationTypes`
- `roles`

### key `practitioner`

Fixture: `practitioner.json`. Paths kept:

- `insured`
- `insuredUntil`
- `practitionerName`
- `practitionerCode`
- `practitionerListName`
- `organizationName`
- `organizationRegCode`
- `platform.name`
- `platform.code`
- `platform.url`

### key `dental-benefit`

Fixture: `dental-benefit.json`. Paths kept:

- `insurance`
- `benefitLevel`
- `balance`
- `validFrom`
- `validUntil`

### key `appointments`

Fixture: `appointments.json`. The fixture holds no data (`[]`): the value is returned as the portal sent it, without `pick`.

### key `referrals`

Fixture: `referrals.json`. Paths kept:

- `idRoot`
- `idExtension`
- `documentCode`
- `dateCreated`
- `serviceCode`
- `displayName`
- `validFrom`
- `validUntil`
- `status`
- `performer`
- `isBookableReferral`
- `isExpired`

### key `prescriptions`

Fixture: `prescriptions.json`. Paths kept:

- `prescriptionMeta.status`
- `prescriptionMeta.created`
- `prescriptionMeta.validUntil`
- `treatment.activeIngredients[].ingredientName`
- `issued.issuedMedicationExtended[].medicationName`

Expected: `expected/overview.json`. `OutputSchema`:

```json
{"type": "object", "properties": {"current-user": {}, "practitioner": {"type": "object", "properties": {"insured": {"type": ["boolean", "null"]}, "insuredUntil": {"type": ["string", "null"]}, "practitionerName": {"type": ["string", "null"]}, "practitionerCode": {"type": ["string", "null"]}, "practitionerListName": {"type": ["string", "null"]}, "organizationName": {"type": ["string", "null"]}, "organizationRegCode": {"type": ["string", "null"]}, "platform": {"type": ["object", "null"], "properties": {"name": {"type": ["string", "null"]}, "code": {"type": ["string", "null"]}, "url": {"type": ["string", "null"]}}}, "error": {"type": "string"}}}, "dental-benefit": {}, "appointments": {}, "referrals": {}, "prescriptions": {}}, "required": ["current-user", "practitioner", "dental-benefit", "appointments", "referrals", "prescriptions"]}
```

The `practitioner` schema in `overview` accepts `null` on the same fields as `profile` (it keeps no `contacts`); `error` is always a string. `appointments`, `referrals` and `prescriptions` hold the projected array of items, not a list envelope; nothing is paged. `prescriptions` is read for 12 months and keeps fewer fields than the `prescriptions` tool, so that the whole result fits.


## `services`

Arguments: `query` (string, optional; shorter than 3 or longer than 64 characters after trimming is `bad_request`; no query lists everything) and `offset` (integer, optional, default 0). Fixture: `digital-registry-services.json`. One item is one element of `result.services`.

Paths kept in every item:

- `code`
- `name`

Expected: `expected/services.json`. `OutputSchema`: the list schema above.

## `providers`

Arguments: `service` (required, `^[A-Z0-9]{3,12}$`) and `offset` (integer, optional, default 0). Fixture: `digital-registry-providers.json`. One item is one element of `result`. A missing or non-boolean `service.referralRequired` is an unreadable answer (`upstream_failure`).

An item is:

- `provider.reg_code`: `provider.regCode`
- `provider.name`: `provider.names.et`
- `county.code`: `county.ehak`
- `county.name`: `county.names.et`
- `referral_required`: `service.referralRequired`

Expected: `expected/providers.json`. `OutputSchema`: the list schema above.

## `slots`

Arguments: `service` (required, `^[A-Z0-9]{3,12}$`), `from` and `to` (`YYYY-MM-DD`; defaults today and today plus 4 months by `op.Now`; `from` not before today, `to` not before `from`, the window at most 12 months), `counties` (up to 20 of `^[0-9]{1,4}$`), `providers` (up to 20 of `^[0-9]{8}$`), `include_paid` (bool, default false), `time_of_day` (`any`, `morning`, `afternoon` or `evening`), `only_bookable` (bool, default false), `weekdays` (up to 7 of `MONDAY` to `SUNDAY`, sent as given), `page` (integer from 1, default 1).

Fixture: `digital-registry-slots.json`; the empty fixture is `digital-registry-slots.empty.json`. Result: one object with `items`, `total` (`pageable.totalSize`), `page` (`pageable.pageNumber`), `has_next` (`pageable.hasNext`) and `result_type` (`resultType`).

One item is one element of `result`:

- `time`: `effectiveTime`
- `practitioner`: `practitioner.givenName` + " " + `practitioner.familyName`
- `provider.reg_code`: `organization.regCode`
- `provider.name`: `organization.name`
- `place`: `location.displayName`
- `payor`: `payor.code`
- `cost`: `payor.cost`, as the portal sent it, null included
- `bookable`: `isBookable`

The slot id and the practitioner id are not returned. A missing or non-boolean `isBookable` on an item, and a missing, null or invalid `pageable` (`pageNumber` below 1, `totalSize` below 0, missing `hasNext`), or `resultType`, is an unreadable answer (`upstream_failure`). If the projected result is larger than the list limit, items are dropped from the end and `has_next` is true.

Expected: `expected/slots.json`. `OutputSchema`:

```json
{"type": "object", "properties": {"items": {"type": "array", "items": {"type": "object"}}, "total": {"type": "integer"}, "page": {"type": "integer"}, "has_next": {"type": "boolean"}, "result_type": {"type": "string"}}, "required": ["items", "total", "page", "has_next", "result_type"]}
```
