import { lastValueFrom, of } from 'rxjs';

import { FieldType, toDataFrame, type AdHocVariableFilter } from '@grafana/data';
import { type TemplateSrv } from '@grafana/runtime';

import { BROWSER_MODE_DISABLED_MESSAGE } from './constants';
import type InfluxDatasource from './datasource';
import { getMockDSInstanceSettings, getMockInfluxDS, mockBackendService, mockTemplateSrv } from './mocks/datasource';
import { mockInfluxQueryRequest } from './mocks/request';
import { mockInfluxFetchResponse, mockMetricFindQueryResponse } from './mocks/response';
import { queryBuilder } from './test/helpers/queryVariableBuilder';
import { type InfluxQuery, InfluxVersion } from './types';

const fetchMock = mockBackendService(mockInfluxFetchResponse());

describe('datasource initialization', () => {
  it('should read the http method from jsonData', () => {
    let ds = getMockInfluxDS(getMockDSInstanceSettings({ httpMode: 'GET' }));
    expect(ds.httpMode).toBe('GET');
    ds = getMockInfluxDS(getMockDSInstanceSettings({ httpMode: 'POST' }));
    expect(ds.httpMode).toBe('POST');
  });
});

describe('InfluxDataSource', () => {
  beforeEach(() => {
    jest.clearAllMocks();
  });

  describe('general checks', () => {
    it('should throw an error when querying data when deprecated access mode', async () => {
      expect.assertions(1);
      const instanceSettings = getMockDSInstanceSettings();
      instanceSettings.access = 'direct';
      const ds = getMockInfluxDS(instanceSettings);
      try {
        await lastValueFrom(ds.query(mockInfluxQueryRequest()));
      } catch (err) {
        if (err instanceof Error) {
          expect(err.message).toBe(BROWSER_MODE_DISABLED_MESSAGE);
        }
      }
    });
  });

  describe('datasource contract', () => {
    let ds: InfluxDatasource;
    const metricFindQueryMock = jest.fn();
    beforeEach(() => {
      jest.clearAllMocks();
      ds = getMockInfluxDS();
      ds.metricFindQuery = metricFindQueryMock;
    });

    afterEach(() => {
      jest.clearAllMocks();
    });

    it('should check the datasource has "getTagKeys" function defined', () => {
      expect(Object.getOwnPropertyNames(Object.getPrototypeOf(ds))).toContain('getTagKeys');
    });

    it('should check the datasource has "getTagValues" function defined', () => {
      expect(Object.getOwnPropertyNames(Object.getPrototypeOf(ds))).toContain('getTagValues');
    });

    it('should be able to call getTagKeys without specifying any parameter', () => {
      ds.getTagKeys();
      expect(metricFindQueryMock).toHaveBeenCalled();
    });

    it('should be able to call getTagValues without specifying anything but key', () => {
      ds.getTagValues({ key: 'test', filters: [] });
      expect(metricFindQueryMock).toHaveBeenCalled();
    });

    it('should use dbName instead of database', () => {
      const instanceSettings = getMockDSInstanceSettings();
      instanceSettings.database = 'should_not_be_used';
      ds = getMockInfluxDS(instanceSettings);
      expect(ds.database).toBe('site');
    });

    it('should fallback to use use database is dbName is not exist', () => {
      const instanceSettings = getMockDSInstanceSettings();
      instanceSettings.database = 'fallback';
      instanceSettings.jsonData.dbName = undefined;
      ds = getMockInfluxDS(instanceSettings);
      expect(ds.database).toBe('fallback');
    });
  });

  describe('metric find query', () => {
    let ds = getMockInfluxDS(getMockDSInstanceSettings());
    it('handles multiple frames', async () => {
      const fetchMockImpl = () => {
        return of(mockMetricFindQueryResponse);
      };

      fetchMock.mockImplementation(fetchMockImpl);
      const values = await ds.getTagValues({ key: 'test_id', filters: [] });
      expect(fetchMock).toHaveBeenCalled();
      expect(values.length).toBe(5);
      expect(values[0].text).toBe('test-t2-1');
    });
  });

  describe('filterQuery in InfluxQL mode', () => {
    const ds = getMockInfluxDS(getMockDSInstanceSettings());

    it('should skip queries without a measurement or raw query', () => {
      expect(ds.filterQuery({ refId: 'A' })).toBe(false);
      expect(ds.filterQuery({ refId: 'A', query: '', measurement: '' })).toBe(false);
      expect(ds.filterQuery({ refId: 'A', rawQuery: true, query: '' })).toBe(false);
      expect(ds.filterQuery({ refId: 'A', rawQuery: false, query: 'SELECT * FROM cpu' })).toBe(false);
    });

    it('should run builder queries with a measurement', () => {
      expect(ds.filterQuery({ refId: 'A', measurement: 'cpu' })).toBe(true);
      expect(ds.filterQuery({ refId: 'A', rawQuery: true, query: '', measurement: 'cpu' })).toBe(true);
    });

    it('should run raw queries with a query', () => {
      expect(ds.filterQuery({ refId: 'A', rawQuery: true, query: 'SELECT * FROM cpu' })).toBe(true);
    });
  });
});

describe('toMetricFindValue', () => {
  it.each([
    [FieldType.string, [null, undefined, 'cpu', '', 'cpu'], [{ text: 'cpu' }, { text: '' }]],
    [FieldType.number, [null, 0, undefined, 2], [{ text: '0' }, { text: '2' }]],
    [FieldType.boolean, [undefined, false, null, true], [{ text: 'false' }, { text: 'true' }]],
  ])('skips nullish %s cells without dropping other values', (type, values, expected) => {
    const ds = getMockInfluxDS();
    const frame = toDataFrame({ fields: [{ name: 'value', type, values }] });
    expect(ds.toMetricFindValue({ data: [frame] })).toEqual(expected);
  });

  it('handles a selected field containing only nullish cells', () => {
    const ds = getMockInfluxDS();
    const frame = toDataFrame({
      fields: [{ name: 'value', type: FieldType.string, values: [null, undefined] }],
    });
    expect(ds.toMetricFindValue({ data: [frame] })).toEqual([]);
  });
});

describe('interpolateQueryExpr', () => {
  const templateSrvStub = {
    replace: jest.fn().mockImplementation((...rest: unknown[]) => 'templateVarReplaced'),
  } as unknown as TemplateSrv;
  let ds = getMockInfluxDS(getMockDSInstanceSettings(), templateSrvStub);

  // Mock console.warn as we expect tests to use it
  beforeEach(() => {
    jest.spyOn(console, 'warn').mockImplementation();
  });
  afterEach(() => {
    jest.restoreAllMocks();
  });

  it('should return the value as it is', () => {
    const value = 'normalValue';
    const variableMock = queryBuilder().withId('tempVar').withName('tempVar').withMulti(false).build();
    const result = ds.interpolateQueryExpr(value, variableMock, 'my query $tempVar');
    const expectation = 'normalValue';
    expect(result).toBe(expectation);
  });

  it('should **not** escape the value when the surrounding slashes do not delimit a regex', () => {
    // A slash after an identifier is division, so `path /$tempVar/` is not a regex
    const value = '/special/path';
    const variableMock = queryBuilder().withId('tempVar').withName('tempVar').withMulti(false).build();
    const result = ds.interpolateQueryExpr(
      value,
      variableMock,
      'select atan(z/sqrt(3.14)), that where path /$tempVar/'
    );
    const expectation = `/special/path`;
    expect(result).toBe(expectation);
  });

  it('should not escape backend macros when the query mixes division and regexes', () => {
    const rawQuery = `SELECT non_negative_derivative(LAST("sent")) / $__interval_ms FROM "eth_out" WHERE $timeFilter AND "mac_address" =~ /^$mac_address$/ GROUP BY time($__interval) fill(previous)`;
    const intervalVar = queryBuilder().withId('__interval').withName('__interval').withMulti(false).build();
    const intervalMsVar = queryBuilder().withId('__interval_ms').withName('__interval_ms').withMulti(false).build();
    expect(ds.interpolateQueryExpr('$__interval', intervalVar, rawQuery)).toBe('$__interval');
    expect(ds.interpolateQueryExpr('$__interval_ms', intervalMsVar, rawQuery)).toBe('$__interval_ms');
  });

  it('should still escape a variable used inside a regex when the query also contains a division', () => {
    const rawQuery = `SELECT non_negative_derivative(LAST("sent")) / $__interval_ms FROM "eth_out" WHERE $timeFilter AND "mac_address" =~ /^$mac_address$/ GROUP BY time($__interval) fill(previous)`;
    const macVar = queryBuilder().withId('mac_address').withName('mac_address').withMulti(false).build();
    expect(ds.interpolateQueryExpr('host (eu/1)', macVar, rawQuery)).toBe('host \\(eu\\/1\\)');
  });

  it('should escape single-value variables used in query builder regex tag values', () => {
    const variableMock = queryBuilder().withId('HPU').withName('HPU').withMulti(false).withIncludeAll(true).build();
    const result = ds.interpolateQueryExpr('n/a', variableMock, '/^$HPU$/');
    expect(result).toBe('n\\/a');
  });

  it('should pipe-join "All" values of a non-multi variable used in a regex tag value', () => {
    const variableMock = queryBuilder().withId('Host').withName('Host').withMulti(false).withIncludeAll(true).build();
    const result = ds.interpolateQueryExpr(['value1.domain.com', 'value2.domain.com'], variableMock, '/^$Host$/');
    expect(result).toBe('(value1\\.domain\\.com|value2\\.domain\\.com)');
  });

  it('should escape regex-significant characters in chained variable queries', () => {
    const variableMock = queryBuilder().withId('hostname').withName('hostname').withMulti(false).build();
    const result = ds.interpolateQueryExpr(
      'BÖRD 01 (test)',
      variableMock,
      'SHOW TAG VALUES WITH KEY = "service" WHERE hostname =~ /^$hostname$/'
    );
    expect(result).toBe('BÖRD 01 \\(test\\)');
  });

  it('should escape variables used in a FROM clause regex', () => {
    const variableMock = queryBuilder().withId('m').withName('m').withMulti(false).build();
    const result = ds.interpolateQueryExpr(
      'cpu (avg)',
      variableMock,
      'SELECT mean("value") FROM /^$m$/ WHERE $timeFilter'
    );
    expect(result).toBe('cpu \\(avg\\)');
  });

  describe('in SQL mode', () => {
    const dsSQL = getMockInfluxDS(getMockDSInstanceSettings({ version: InfluxVersion.SQL }), templateSrvStub);
    const rawSql = `SELECT "time", "percentile50_ms" FROM "ping" WHERE ("host" = '$host' AND "url" = '$url')`;

    it('should not regex-escape string values', () => {
      const variableMock = queryBuilder().withId('url').withName('url').withMulti(false).build();
      expect(dsSQL.interpolateQueryExpr('cloudflare-dns.com', variableMock, rawSql)).toBe('cloudflare-dns.com');
    });

    it("should double embedded quotes in single values so = '$var' stays valid", () => {
      const variableMock = queryBuilder().withId('host').withName('host').withMulti(false).build();
      expect(dsSQL.interpolateQueryExpr("Bob's Server", variableMock, rawSql)).toBe("Bob''s Server");
    });

    it('should quote a single-selection multi variable for use with IN', () => {
      const variableMock = queryBuilder().withId('City').withName('City').withMulti().build();
      const result = dsSQL.interpolateQueryExpr(
        ['Amsterdam'],
        variableMock,
        `SELECT * FROM "weather" WHERE "city" IN ($City)`
      );
      expect(result).toBe(`'Amsterdam'`);
    });

    it('should quote a repeated-panel string value of a multi variable for use with IN', () => {
      const variableMock = queryBuilder().withId('City').withName('City').withMulti().build();
      const result = dsSQL.interpolateQueryExpr(
        'Amsterdam',
        variableMock,
        `SELECT * FROM "weather" WHERE "city" IN ($City)`
      );
      expect(result).toBe(`'Amsterdam'`);
    });

    it('should quote values that start with digits for use with IN', () => {
      const variableMock = queryBuilder().withId('ip').withName('ip').withMulti(false).withIncludeAll().build();
      expect(dsSQL.interpolateQueryExpr('10.0.0.1', variableMock, `SELECT * FROM "hosts" WHERE "ip" IN ($ip)`)).toBe(
        `'10.0.0.1'`
      );
    });

    it('should double embedded quotes in values that start with digits', () => {
      const variableMock = queryBuilder().withId('host').withName('host').withMulti(false).build();
      expect(dsSQL.interpolateQueryExpr("5' cable", variableMock, rawSql)).toBe("5'' cable");
    });

    it('should quote a single string value of an include-all variable for use with IN', () => {
      const variableMock = queryBuilder().withId('city').withName('city').withMulti(false).withIncludeAll().build();
      expect(dsSQL.interpolateQueryExpr("s'Hertogenbosch", variableMock, rawSql)).toBe(`'s''Hertogenbosch'`);
    });

    it('should quote and comma-join multiple values for use with IN', () => {
      const variableMock = queryBuilder().withId('City').withName('City').withMulti().build();
      const result = dsSQL.interpolateQueryExpr(
        ['Amsterdam', "s'Hertogenbosch"],
        variableMock,
        `SELECT * FROM "weather" WHERE "city" IN ($City)`
      );
      expect(result).toBe(`'Amsterdam', 's''Hertogenbosch'`);
    });
  });

  it('should return the escaped value if the value wrapped in regex', () => {
    const value = '/special/path';
    const variableMock = queryBuilder().withId('tempVar').withName('tempVar').withMulti(false).build();
    const result = ds.interpolateQueryExpr(
      value,
      variableMock,
      'select atan(z/sqrt(3.14)), that where path =~ /$tempVar/'
    );
    const expectation = `\\/special\\/path`;
    expect(result).toBe(expectation);
  });

  it('should return the escaped value if the value wrapped in regex 2', () => {
    const value = '/special/path';
    const variableMock = queryBuilder().withId('tempVar').withName('tempVar').withMulti(false).build();
    const result = ds.interpolateQueryExpr(
      value,
      variableMock,
      'select atan(z/sqrt(3.14)), that where path !~ /^$tempVar$/'
    );
    const expectation = `\\/special\\/path`;
    expect(result).toBe(expectation);
  });

  it('should return the escaped value if the value wrapped in regex 3', () => {
    const value = ['env', 'env2', 'env3'];
    const variableMock = queryBuilder()
      .withId('tempVar')
      .withName('tempVar')
      .withMulti(false)
      .withIncludeAll(true)
      .build();
    const result = ds.interpolateQueryExpr(
      value,
      variableMock,
      'select atan(z/sqrt(3.14)), thing from path =~ /^($tempVar)$/'
    );
    const expectation = `(env|env2|env3)`;
    expect(result).toBe(expectation);
  });

  it('should **not** return the escaped value if the value **is not** wrapped in regex', () => {
    const value = '/special/path';
    const variableMock = queryBuilder().withId('tempVar').withName('tempVar').withMulti(false).build();
    const result = ds.interpolateQueryExpr(value, variableMock, `select that where path = '$tempVar'`);
    const expectation = `/special/path`;
    expect(result).toBe(expectation);
  });

  it('should **not** return the escaped value if the value **is not** wrapped in regex 2', () => {
    const value = '12.2';
    const variableMock = queryBuilder().withId('tempVar').withName('tempVar').withMulti(false).build();
    const result = ds.interpolateQueryExpr(value, variableMock, `select that where path = '$tempVar'`);
    const expectation = `12.2`;
    expect(result).toBe(expectation);
  });

  it('should escape the value **always** if the variable is a multi-value variable', () => {
    const value = [`/special/path`, `/some/other/path`];
    const variableMock = queryBuilder().withId('tempVar').withName('tempVar').withMulti().build();
    const result = ds.interpolateQueryExpr(value, variableMock, `select that where path = '$tempVar'`);
    const expectation = `(\\/special\\/path|\\/some\\/other\\/path)`;
    expect(result).toBe(expectation);
  });

  it('should escape and join with the pipe even the variable is not multi-value', () => {
    const variableMock = queryBuilder()
      .withId('tempVar')
      .withName('tempVar')
      .withCurrent('All', '$__all')
      .withMulti(false)
      .withAllValue('')
      .withIncludeAll()
      .withOptions(
        {
          text: 'All',
          value: '$__all',
        },
        {
          text: `/special/path`,
          value: `/special/path`,
        },
        {
          text: `/some/other/path`,
          value: `/some/other/path`,
        }
      )
      .build();
    const value = [`/special/path`, `/some/other/path`];
    const result = ds.interpolateQueryExpr(value, variableMock, `select that where path =~ /$tempVar/`);
    const expectation = `(\\/special\\/path|\\/some\\/other\\/path)`;
    expect(result).toBe(expectation);
  });

  it('should **not** return the escaped value if the value **is not** wrapped in regex and the query is more complex (e.g. text is contained between two / but not a regex', () => {
    const value = 'testmatch';
    const variableMock = queryBuilder().withId('tempVar').withName('tempVar').withMulti(false).build();
    const result = ds.interpolateQueryExpr(
      value,
      variableMock,
      `select value where ("tag"::tag =~ /value/) AND where other = $tempVar $timeFilter GROUP BY time($__interval) tz('Europe/London')`
    );
    const expectation = `testmatch`;
    expect(result).toBe(expectation);
  });

  it('should return floating point number as it is', () => {
    const variableMock = queryBuilder()
      .withId('tempVar')
      .withName('tempVar')
      .withMulti(false)
      .withOptions({
        text: `1.0`,
        value: `1.0`,
      })
      .build();
    const value = `1.0`;
    const result = ds.interpolateQueryExpr(value, variableMock, `select value / $tempVar from /^measurement$/`);
    const expectation = `1.0`;
    expect(result).toBe(expectation);
  });

  it('template var in adhoc', () => {
    const templateVarName = '$templateVarName';
    const templateVarValue = 'templateVarValue';
    const templateSrvStub = {
      replace: jest
        .fn()
        .mockImplementation((target?: string) => (target === templateVarName ? templateVarValue : target)),
    } as unknown as TemplateSrv;
    const ds = getMockInfluxDS(getMockDSInstanceSettings(), templateSrvStub);
    ds.version = InfluxVersion.SQL;
    const adhocFilter: AdHocVariableFilter[] = [{ key: 'bar', value: templateVarName, operator: '=' }];
    const result = ds.applyTemplateVariables(mockInfluxQueryRequest() as unknown as InfluxQuery, {}, adhocFilter);
    expect(result.tags![0].value).toBe(templateVarValue);
    expect(result.adhocFilters![0].value).toBe(templateVarValue);
  });
});

describe('InfluxQL variable interpolation', () => {
  const templateSrv = mockTemplateSrv((target = '', scopedVars) =>
    target.replace(/\$(\w+)/g, (match, name) => scopedVars?.[name]?.value ?? match)
  );
  const ds = getMockInfluxDS(getMockDSInstanceSettings(), templateSrv);

  it('uses the group key of each repeated panel for the same query', () => {
    const query = { refId: 'A', groupBy: [{ type: 'tag', params: ['$groupKey'] }] };

    for (const key of ['host', 'region']) {
      const result = ds.applyTemplateVariables(query, { groupKey: { value: key } });
      expect(result.groupBy?.[0].params).toEqual([key]);
    }
  });

  it('leaves interval macros for the backend without changing the request intervals', () => {
    const scopedVars = { __interval: { value: '5m' }, __interval_ms: { value: 300000 } };
    const query = {
      refId: 'A',
      groupBy: [{ type: 'time', params: ['$__interval'] }],
      select: [[{ type: 'math', params: ['/ $__interval_ms'] }]],
    };

    const result = ds.applyTemplateVariables(query, scopedVars);

    expect(result.groupBy?.[0].params).toEqual(['$__interval']);
    expect(result.select?.[0][0].params).toEqual(['/ $__interval_ms']);
    expect(scopedVars.__interval.value).toBe('5m');
    expect(scopedVars.__interval_ms.value).toBe(300000);
  });

  it('strips the regex wrapper only from the interpolated equality filter', () => {
    const query = {
      refId: 'A',
      tags: [
        { key: 'host', operator: '=', value: '/^$host$/' },
        { key: 'host', operator: '!~', value: '/^$host$/' },
      ],
    };

    const [result] = ds.interpolateVariablesInQueries([query], { host: { value: 'server1' } });

    expect(result.tags?.[0].value).toBe('server1');
    expect(result.tags?.[1].value).toBe('/^server1$/');
    expect(query.tags[0].value).toBe('/^$host$/');
  });
});

describe('interpolateVariablesInQueries', () => {
  const templateSrvStub = {
    replace: jest.fn().mockImplementation((target: string) => {
      if (target === '$database') {
        return 'test_db';
      }
      if (target === '$measurement') {
        return 'cpu_usage';
      }
      if (target === 'SELECT * FROM $measurement WHERE database = "$database"') {
        return 'SELECT * FROM cpu_usage WHERE database = "test_db"';
      }
      if (target === 'SELECT * FROM $measurement') {
        return 'SELECT * FROM cpu_usage';
      }
      if (target === '$server') {
        return 'prod-server';
      }
      return target;
    }),
  } as unknown as TemplateSrv;
  let dsInfluxQL = getMockInfluxDS(getMockDSInstanceSettings(), templateSrvStub);
  let dsFlux = getMockInfluxDS(getMockDSInstanceSettings({ version: InfluxVersion.Flux }), templateSrvStub);
  let dsSQL = getMockInfluxDS(getMockDSInstanceSettings({ version: InfluxVersion.SQL }), templateSrvStub);

  beforeEach(() => {
    jest.clearAllMocks();
  });

  it('should return an empty array if there are no queries', () => {
    const result = dsInfluxQL.interpolateVariablesInQueries([], {}, []);
    expect(result).toEqual([]);
  });

  it('should interpolate template variables in query rawQuery (Flux)', () => {
    const queries: InfluxQuery[] = [
      {
        refId: 'A',
        rawQuery: true,
        query: 'SELECT * FROM $measurement WHERE database = "$database"',
      } as InfluxQuery,
    ];

    const result = dsFlux.interpolateVariablesInQueries(queries, {}, []);

    expect(result).toHaveLength(1);
    expect(result[0].query).toBe('SELECT * FROM cpu_usage WHERE database = "test_db"');
  });

  it('should apply adhoc filters to queries (InfluxQL)', () => {
    const queries: InfluxQuery[] = [
      {
        refId: 'A',
        rawQuery: false,
        measurement: 'cpu',
        tags: [],
      } as InfluxQuery,
    ];

    const adhocFilters: AdHocVariableFilter[] = [
      { key: 'host', value: 'server1', operator: '=' },
      { key: 'region', value: 'us-east', operator: '=' },
    ];

    const result = dsInfluxQL.interpolateVariablesInQueries(queries, {}, adhocFilters);

    expect(result).toHaveLength(1);
    expect(result[0].adhocFilters).toEqual(adhocFilters);
  });

  it('should apply adhoc filters to queries (SQL)', () => {
    const queries: InfluxQuery[] = [
      {
        refId: 'A',
        rawQuery: false,
        measurement: 'cpu',
        tags: [],
      } as InfluxQuery,
    ];

    const adhocFilters: AdHocVariableFilter[] = [
      { key: 'host', value: 'server1', operator: '=' },
      { key: 'region', value: 'us-east', operator: '=' },
    ];

    const result = dsSQL.interpolateVariablesInQueries(queries, {}, adhocFilters);

    expect(result).toHaveLength(1);
    expect(result[0].adhocFilters).toEqual(adhocFilters);
  });

  it('should interpolate template variables in adhoc filter values (InfluxQL)', () => {
    const templateSrvWithAdhoc = {
      replace: jest.fn().mockImplementation((target: string) => {
        if (target === '$server') {
          return 'prod-server';
        }
        return target;
      }),
    } as unknown as TemplateSrv;

    const ds = getMockInfluxDS(getMockDSInstanceSettings({ version: InfluxVersion.InfluxQL }), templateSrvWithAdhoc);
    const queries: InfluxQuery[] = [
      {
        refId: 'A',
        rawQuery: false,
        measurement: 'cpu',
        tags: [],
      } as InfluxQuery,
    ];

    const adhocFilters: AdHocVariableFilter[] = [{ key: 'host', value: '$server', operator: '=' }];

    const result = ds.interpolateVariablesInQueries(queries, {}, adhocFilters);

    expect(result[0].adhocFilters![0].value).toBe('prod-server');
  });

  it('should preserve existing tags when applying adhoc filters', () => {
    const queries: InfluxQuery[] = [
      {
        refId: 'A',
        rawQuery: false,
        measurement: 'cpu',
        tags: [{ key: 'datacenter', value: 'dc1', operator: '=' }],
      } as InfluxQuery,
    ];

    const adhocFilters: AdHocVariableFilter[] = [{ key: 'host', value: 'server1', operator: '=' }];

    const result = dsInfluxQL.interpolateVariablesInQueries(queries, {}, adhocFilters);

    expect(result[0].tags?.length).toEqual(2);
    expect(result[0].tags![0]).toEqual({ key: 'datacenter', value: 'dc1', operator: '=' });
    expect(result[0].tags![1]).toEqual({ key: 'host', value: 'server1', operator: '=' });
    expect(result[0].adhocFilters).toEqual(adhocFilters);
  });

  it('should handle empty adhoc filters array', () => {
    const queries: InfluxQuery[] = [
      {
        refId: 'A',
        rawQuery: true,
        query: 'SELECT * FROM cpu',
      } as InfluxQuery,
    ];

    const result = dsInfluxQL.interpolateVariablesInQueries(queries, {}, []);

    expect(result).toHaveLength(1);
    expect(result[0].adhocFilters).toEqual([]);
  });
});
